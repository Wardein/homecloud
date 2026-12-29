// Package files zeigt den freigegebenen Ordner: als Widget auf der Startseite
// und als eigene Seite zum Stöbern, Hochladen und Aufräumen.
package files

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"io/fs"
	"log/slog"
	"math"
	"net/http"
	"path"
	"strconv"
	"strings"
	"time"

	"golang.org/x/sys/unix"

	"homecloud/internal/auth"
	"homecloud/internal/dashboard"
	"homecloud/internal/files"
	"homecloud/web"
)

type Widget struct {
	store     *files.Store
	templates *template.Template
}

func New(store *files.Store) (*Widget, error) {
	templates, err := web.Templates("widgets/files.html")
	if err != nil {
		return nil, err
	}
	return &Widget{store, templates}, nil
}

func (*Widget) Type() string                   { return "files" }
func (*Widget) Title() string                  { return "Dateien" }
func (*Widget) Icon() string                   { return "📁" }
func (*Widget) Description() string            { return "Ordner auf dem Server" }
func (*Widget) DefaultConfig() json.RawMessage { return json.RawMessage("{}") }
func (*Widget) DefaultSize() (w, h int)        { return 6, 4 }
func (*Widget) Routes(*http.ServeMux)          {}

// Handler beantwortet alles unter /files/.
func (f *Widget) Handler() http.Handler {
	mux := http.NewServeMux()
	handle := func(pattern string, next func(http.ResponseWriter, *http.Request) error) {
		mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
			if err := next(w, r); err != nil {
				status, text := describe(err)
				if status == http.StatusInternalServerError {
					slog.Error("Dateizugriff fehlgeschlagen", "path", r.URL.Path, "err", err)
				}
				http.Error(w, text, status)
			}
		})
	}
	handle("GET /files/list", f.list)
	handle("GET /files/raw", f.raw)
	handle("POST /files/mkdir", f.mkdir)
	handle("POST /files/ask", f.ask)
	handle("POST /files/rename", f.rename)
	handle("POST /files/move", f.move)
	handle("POST /files/delete", f.delete)
	handle("GET /files/trash", f.showTrash)
	handle("POST /files/trash/restore", f.restore)
	handle("POST /files/trash/purge", f.purge)
	handle("POST /files/uploads", f.startUpload)
	handle("PATCH /files/uploads/{id}", f.appendUpload)
	handle("DELETE /files/uploads/{id}", f.cancelUpload)
	return mux
}

// describe übersetzt Fehler in einen Hinweis für den Browser.
func describe(err error) (status int, text string) {
	switch {
	case errors.Is(err, files.ErrUnavailable):
		return http.StatusServiceUnavailable, "Die Festplatte ist nicht verbunden."
	case errors.Is(err, files.ErrReadOnly), errors.Is(err, unix.EROFS):
		return http.StatusForbidden, "Hier lässt sich nichts ändern, der Bereich ist schreibgeschützt."
	case errors.Is(err, files.ErrProtected):
		return http.StatusForbidden, "Das liegt in einem geschützten Ordner. Bitte die Änderung bestätigen."
	case errors.Is(err, files.ErrNoSpace), errors.Is(err, unix.ENOSPC):
		return http.StatusInsufficientStorage, "Auf der Festplatte ist nicht genug Platz."
	case errors.Is(err, files.ErrTooLarge):
		return http.StatusRequestEntityTooLarge, "Die Datei ist größer als erlaubt."
	case errors.Is(err, files.ErrName):
		return http.StatusBadRequest, `Dieser Name geht nicht. Nicht erlaubt sind / \ : * ? " < > |, ein Punkt am Anfang oder Ende und Leerzeichen am Rand.`
	case errors.Is(err, files.ErrInsideItem):
		return http.StatusBadRequest, "Ein Ordner lässt sich nicht in sich selbst verschieben."
	case errors.Is(err, files.ErrBusy), errors.Is(err, files.ErrOffset):
		return http.StatusConflict, "Der Upload läuft schon."
	case errors.Is(err, fs.ErrExist):
		return http.StatusConflict, "Diesen Namen gibt es hier schon."
	case errors.Is(err, fs.ErrNotExist), errors.Is(err, unix.ENOTDIR):
		return http.StatusNotFound, "Das gibt es nicht mehr."
	case errors.Is(err, fs.ErrPermission):
		return http.StatusForbidden, "Homecloud hat dafür keine Rechte auf der Festplatte."
	case errors.Is(err, unix.EXDEV):
		return http.StatusBadRequest, "Das Ziel liegt auf einer anderen Festplatte."
	}
	return http.StatusInternalServerError, "Interner Fehler"
}

// size schreibt Bytes lesbar auf, z. B. "4,7 GB".
func size(n int64) string {
	units := []string{"Byte", "kB", "MB", "GB", "TB"}
	f, unit := float64(n), 0
	for f >= 999.5 && unit < len(units)-1 {
		f, unit = f/1000, unit+1
	}
	digits := 0
	if unit > 0 && f < 9.95 {
		digits = 1
	}
	return strings.Replace(strconv.FormatFloat(f, 'f', digits, 64), ".", ",", 1) + " " + units[unit]
}

type item struct {
	files.Entry
	SizeText  string
	Date      string
	Preview   bool // öffnet sich im Browser
	Protected bool
}

func (f *Widget) items(dir string) ([]item, error) {
	entries, err := f.store.List(dir)
	if err != nil {
		return nil, err
	}
	list := make([]item, len(entries))
	for i, e := range entries {
		list[i] = item{Entry: e, Date: e.Modified.Local().Format("02.01.2006"), Protected: f.store.InProtected(e.Path)}
		if !e.Dir {
			_, list[i].Preview = inlineTypes[strings.ToLower(path.Ext(e.Name))]
			list[i].SizeText = size(e.Size)
		}
	}
	return list, nil
}

type disk struct {
	Free, Total string
	Percent     int
}

func (f *Widget) disk() (disk, error) {
	sp, err := f.store.Space()
	if err != nil {
		return disk{}, err
	}
	d := disk{Free: size(sp.Free), Total: size(sp.Total)}
	if sp.Total > 0 {
		d.Percent = int(math.Round(100 * float64(sp.Total-sp.Free) / float64(sp.Total)))
	}
	return d, nil
}

func (f *Widget) Render(_ context.Context, inst dashboard.Instance) (template.HTML, error) {
	v := struct {
		InstanceID int64
		Problem    string
		Disk       disk
		Items      []item
	}{InstanceID: inst.ID}
	var err error
	if v.Items, err = f.items(""); err == nil {
		v.Disk, err = f.disk()
	}
	if err != nil {
		// Auch andere Lesefehler, etwa einer sterbenden Platte, gehören
		// hierher und nicht als "Interner Fehler" auf die Startseite.
		slog.Warn("Dateien nicht lesbar", "err", err)
		_, v.Problem = describe(err)
	}
	var buf bytes.Buffer
	err = f.templates.ExecuteTemplate(&buf, "widget", v)
	return template.HTML(buf.String()), err
}

type crumb struct{ Name, Path string }

func crumbs(dir string) []crumb {
	list := []crumb{{"Alle Dateien", ""}}
	if dir == "" {
		return list
	}
	at := ""
	for part := range strings.SplitSeq(dir, "/") {
		at = path.Join(at, part)
		list = append(list, crumb{part, at})
	}
	return list
}

type listView struct {
	Dir       string
	Crumbs    []crumb
	Problem   string
	Notice    string
	Error     string
	Disk      disk
	Items     []item
	Writable  bool
	Protected bool
}

// cleanDir bereinigt einen Ordner aus dem Browser für die Anzeige. Ob es ihn
// gibt und er erlaubt ist, prüft der Store.
func cleanDir(dir string) string { return strings.TrimPrefix(path.Clean("/"+dir), "/") }

func (f *Widget) list(w http.ResponseWriter, r *http.Request) error {
	return f.writeList(w, r.FormValue("dir"), "", "")
}

func (f *Widget) writeList(w http.ResponseWriter, dir, notice, problem string) error {
	v := listView{Dir: cleanDir(dir), Notice: notice, Error: problem, Writable: f.store.Writable()}
	v.Crumbs, v.Protected = crumbs(v.Dir), f.store.InProtected(v.Dir)
	var err error
	if v.Items, err = f.items(v.Dir); err == nil {
		v.Disk, err = f.disk()
	}
	if err != nil {
		var status int
		status, v.Problem = describe(err)
		if status == http.StatusInternalServerError {
			slog.Error("Ordner nicht lesbar", "ordner", v.Dir, "err", err)
			v.Problem = "Der Ordner lässt sich nicht lesen."
		}
		v.Writable = false
	}
	return f.write(w, http.StatusOK, "list", v)
}

func (f *Widget) write(w http.ResponseWriter, status int, name string, data any) error {
	return dashboard.WriteTemplate(w, status, f.templates, name, data)
}

// inlineTypes öffnen sich im Browser. Alles andere wird nur heruntergeladen,
// vor allem HTML und SVG: Darin könnte Code stecken, der mit deiner Anmeldung
// liefe.
var inlineTypes = map[string]string{
	".jpg": "image/jpeg", ".jpeg": "image/jpeg", ".png": "image/png", ".gif": "image/gif",
	".webp": "image/webp", ".avif": "image/avif", ".bmp": "image/bmp",
	".pdf": "application/pdf",
	".txt": "text/plain; charset=utf-8", ".md": "text/plain; charset=utf-8", ".log": "text/plain; charset=utf-8",
	".csv": "text/plain; charset=utf-8", ".json": "text/plain; charset=utf-8", ".srt": "text/plain; charset=utf-8",
	".mp4": "video/mp4", ".m4v": "video/mp4", ".webm": "video/webm", ".mov": "video/quicktime", ".mkv": "video/x-matroska",
	".mp3": "audio/mpeg", ".m4a": "audio/mp4", ".ogg": "audio/ogg", ".opus": "audio/ogg", ".flac": "audio/flac", ".wav": "audio/wav",
}

func (f *Widget) raw(w http.ResponseWriter, r *http.Request) error {
	file, info, err := f.store.Open(r.FormValue("path"))
	if err != nil {
		return err
	}
	defer file.Close()
	name := path.Base(cleanDir(r.FormValue("path")))
	contentType, inline := inlineTypes[strings.ToLower(path.Ext(name))]
	if !inline || r.FormValue("download") != "" {
		contentType = "application/octet-stream"
		w.Header().Set("Content-Disposition", contentDisposition("attachment", name))
	} else {
		w.Header().Set("Content-Disposition", contentDisposition("inline", name))
	}
	w.Header().Set("Content-Type", contentType)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cache-Control", "private, no-cache")
	http.ServeContent(w, r, name, info.ModTime(), file)
	return nil
}

// contentDisposition nennt den Dateinamen nach RFC 6266, mit Umlauten.
func contentDisposition(kind, name string) string {
	var b strings.Builder
	for _, c := range []byte(name) {
		if c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || strings.IndexByte("-._~", c) >= 0 {
			b.WriteByte(c)
		} else {
			fmt.Fprintf(&b, "%%%02X", c)
		}
	}
	return kind + "; filename*=UTF-8''" + b.String()
}

func (f *Widget) mkdir(w http.ResponseWriter, r *http.Request) error {
	dir, name := r.PostFormValue("dir"), strings.TrimSpace(r.PostFormValue("name"))
	if err := f.store.Mkdir(dir, name); err != nil {
		return err
	}
	return f.writeList(w, dir, "Ordner „"+name+"“ angelegt.", "")
}

// askView fragt vor einer Änderung nach: neuer Name, Zielordner oder
// Bestätigung.
type askView struct {
	Action    string // "rename", "move" oder "delete"
	Dir       string
	Paths     []string
	Names     []string
	Name      string
	Protected bool
	Error     string

	// Nur beim Verschieben
	Dest    string
	Crumbs  []crumb
	Folders []item
	Here    bool // Ziel ist der bisherige Ordner
}

func (f *Widget) ask(w http.ResponseWriter, r *http.Request) error {
	if err := r.ParseForm(); err != nil {
		return files.ErrName
	}
	return f.writeAsk(w, http.StatusOK, r, r.PostForm.Get("action"), "")
}

func (f *Widget) writeAsk(w http.ResponseWriter, status int, r *http.Request, action, problem string) error {
	v := askView{Action: action, Dir: cleanDir(r.PostForm.Get("dir")), Paths: r.PostForm["path"], Error: problem}
	if len(v.Paths) == 0 {
		return f.writeList(w, v.Dir, "", "Bitte zuerst etwas auswählen.")
	}
	for _, p := range v.Paths {
		v.Names = append(v.Names, path.Base(p))
		v.Protected = v.Protected || f.store.Protected(cleanDir(p))
	}
	switch action {
	case "rename":
		if len(v.Paths) != 1 {
			return f.writeList(w, v.Dir, "", "Zum Umbenennen bitte genau einen Eintrag auswählen.")
		}
		v.Name = v.Names[0]
		if name := r.PostForm.Get("name"); name != "" {
			v.Name = name
		}
	case "move":
		v.Dest = v.Dir
		// Der angeklickte Ordner steht hinter dem bisherigen Ziel.
		if dest := r.PostForm["dest"]; len(dest) > 0 {
			v.Dest = cleanDir(dest[len(dest)-1])
		}
		v.Here, v.Crumbs = v.Dest == v.Dir, crumbs(v.Dest)
		all, err := f.items(v.Dest)
		if err != nil {
			return err
		}
		for _, e := range all {
			moving := false
			for _, p := range v.Paths {
				moving = moving || p == e.Path
			}
			if e.Dir && !moving {
				v.Folders = append(v.Folders, e)
			}
		}
	case "delete":
	default:
		return fs.ErrNotExist
	}
	return f.write(w, status, "ask", v)
}

func (f *Widget) rename(w http.ResponseWriter, r *http.Request) error {
	if err := r.ParseForm(); err != nil {
		return files.ErrName
	}
	name := strings.TrimSpace(r.PostForm.Get("name"))
	_, err := f.store.Rename(r.PostForm.Get("path"), name, r.PostForm.Get("confirmed") == "1")
	if errors.Is(err, files.ErrName) || errors.Is(err, fs.ErrExist) || errors.Is(err, files.ErrProtected) {
		_, text := describe(err)
		return f.writeAsk(w, http.StatusUnprocessableEntity, r, "rename", text)
	}
	if err != nil {
		return err
	}
	return f.writeList(w, r.PostForm.Get("dir"), "Umbenannt in „"+name+"“.", "")
}

func (f *Widget) move(w http.ResponseWriter, r *http.Request) error {
	dest := r.PostFormValue("dest")
	return f.each(w, r, "move", "verschoben", func(p string, confirmed bool) error {
		return f.store.Move(p, dest, confirmed)
	})
}

func (f *Widget) delete(w http.ResponseWriter, r *http.Request) error {
	return f.each(w, r, "delete", "in den Papierkorb gelegt", f.store.Delete)
}

// each wendet eine Änderung auf alle ausgewählten Einträge an. Klappt einer
// nicht, geht es mit den übrigen weiter.
func (f *Widget) each(w http.ResponseWriter, r *http.Request, action, done string, change func(p string, confirmed bool) error) error {
	if err := r.ParseForm(); err != nil {
		return files.ErrName
	}
	confirmed := r.PostForm.Get("confirmed") == "1"
	paths := r.PostForm["path"]
	for _, p := range paths {
		if !confirmed && f.store.Protected(cleanDir(p)) {
			_, text := describe(files.ErrProtected)
			return f.writeAsk(w, http.StatusUnprocessableEntity, r, action, text)
		}
	}
	count := 0
	var problems []string
	for _, p := range paths {
		if err := change(p, confirmed); err != nil {
			status, text := describe(err)
			if status == http.StatusInternalServerError {
				slog.Error("Dateizugriff fehlgeschlagen", "aktion", action, "err", err)
			}
			problems = append(problems, "„"+path.Base(p)+"“: "+text)
			continue
		}
		count++
	}
	notice := ""
	if count > 0 {
		notice = plural(count) + " " + done + "."
	}
	return f.writeList(w, r.PostForm.Get("dir"), notice, strings.Join(problems, " "))
}

func plural(n int) string {
	if n == 1 {
		return "1 Eintrag"
	}
	return strconv.Itoa(n) + " Einträge"
}

type trashItem struct {
	files.Trashed
	SizeText, Date string
}

func (f *Widget) showTrash(w http.ResponseWriter, _ *http.Request) error {
	return f.writeTrash(w, "")
}

func (f *Widget) writeTrash(w http.ResponseWriter, notice string) error {
	list, err := f.store.Trash()
	if err != nil {
		return err
	}
	v := struct {
		Notice   string
		Items    []trashItem
		Writable bool
	}{Notice: notice, Writable: f.store.Writable()}
	for _, t := range list {
		i := trashItem{Trashed: t, Date: t.Deleted.Local().Format("02.01.2006 15:04")}
		if !t.Dir {
			i.SizeText = size(t.Size)
		}
		v.Items = append(v.Items, i)
	}
	return f.write(w, http.StatusOK, "trash", v)
}

func (f *Widget) restore(w http.ResponseWriter, r *http.Request) error {
	to, err := f.store.Restore(r.PostFormValue("id"))
	if err != nil {
		return err
	}
	return f.writeTrash(w, "Wiederhergestellt: "+to)
}

func (f *Widget) purge(w http.ResponseWriter, r *http.Request) error {
	if err := r.ParseForm(); err != nil {
		return files.ErrName
	}
	if err := f.store.EmptyTrash(r.PostForm["id"]); err != nil {
		return err
	}
	return f.writeTrash(w, plural(len(r.PostForm["id"]))+" endgültig gelöscht.")
}

// uploadState sagt files.js, wie weit ein Upload ist.
type uploadState struct {
	ID     string `json:"id"`
	Offset int64  `json:"offset"`
	Path   string `json:"path,omitempty"` // gesetzt, wenn die Datei fertig ist
}

func writeState(w http.ResponseWriter, s uploadState) error {
	w.Header().Set("Content-Type", "application/json")
	return json.NewEncoder(w).Encode(s)
}

func (f *Widget) startUpload(w http.ResponseWriter, r *http.Request) error {
	var u files.Upload
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&u); err != nil {
		http.Error(w, "Ungültige Anfrage", http.StatusBadRequest)
		return nil
	}
	id, offset, err := f.store.StartUpload(auth.CurrentUser(r.Context()).ID, u)
	if err != nil {
		return err
	}
	return writeState(w, uploadState{ID: id, Offset: offset})
}

func (f *Widget) appendUpload(w http.ResponseWriter, r *http.Request) error {
	offset, err := strconv.ParseInt(r.Header.Get("Upload-Offset"), 10, 64)
	if err != nil {
		http.Error(w, "Upload-Offset fehlt", http.StatusBadRequest)
		return nil
	}
	id := r.PathValue("id")
	started := time.Now()
	now, final, err := f.store.Append(id, offset, r.Body)
	if err != nil {
		if r.Context().Err() != nil {
			slog.Info("Upload unterbrochen", "bytes", now, "dauer", time.Since(started))
			return nil // niemand mehr da, der die Antwort liest
		}
		return err
	}
	return writeState(w, uploadState{id, now, final})
}

func (f *Widget) cancelUpload(w http.ResponseWriter, r *http.Request) error {
	if err := f.store.CancelUpload(r.PathValue("id")); err != nil {
		return err
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}
