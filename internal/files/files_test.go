package files

import (
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/iotest"
	"time"
)

func newStore(t *testing.T, names ...string) (*Store, string) {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "platte")
	for _, name := range append([]string{""}, names...) {
		p := filepath.Join(dir, name)
		if name == "" || strings.HasSuffix(name, "/") {
			if err := os.MkdirAll(p, 0o755); err != nil {
				t.Fatal(err)
			}
			continue
		}
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(name), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	s, err := New(Options{Path: dir, Writable: true, Protected: []string{"/Jellyfin/"}})
	if err != nil {
		t.Fatal(err)
	}
	return s, dir
}

func (s *Store) names(t *testing.T, dir string) string {
	t.Helper()
	list, err := s.List(dir)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range list {
		names = append(names, e.Name)
	}
	return strings.Join(names, "|")
}

func want(t *testing.T, got, want string) {
	t.Helper()
	if got != want {
		t.Errorf("erhalten %q, erwartet %q", got, want)
	}
}

func wantErr(t *testing.T, got, want error) {
	t.Helper()
	if !errors.Is(got, want) {
		t.Errorf("Fehler %v, erwartet %v", got, want)
	}
}

func TestStaysInside(t *testing.T) {
	s, dir := newStore(t, "a.txt", ".geheim", ".homecloud/trash/x", "lost+found/", "Ordner/b.txt")
	outside := filepath.Join(filepath.Dir(dir), "außen.txt")
	if err := os.WriteFile(outside, []byte("geheim"), 0o644); err != nil {
		t.Fatal(err)
	}
	for link, target := range map[string]string{"raus": outside, "rausordner": filepath.Dir(dir), "innen": "a.txt"} {
		if err := os.Symlink(target, filepath.Join(dir, link)); err != nil {
			t.Fatal(err)
		}
	}
	want(t, s.names(t, ""), "Ordner|a.txt|innen")
	for _, p := range []string{"../außen.txt", "raus", "rausordner/außen.txt", ".geheim", "Ordner/../.homecloud/trash/x", "", "Ordner"} {
		if f, _, err := s.Open(p); err == nil {
			f.Close()
			t.Errorf("%q ließ sich öffnen", p)
		}
	}
	for _, d := range []string{"rausordner", "../..", ".homecloud"} {
		if err := s.Move("a.txt", d, true); err == nil && d != "../.." {
			t.Errorf("nach %q verschoben", d)
		}
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(dir), "a.txt")); err == nil {
		t.Error("Datei ist ausgebrochen")
	}
}

// Ohne eingehängte Platte darf nichts gelesen oder geschrieben werden.
func TestRequireMount(t *testing.T) {
	s, dir := newStore(t, "a.txt")
	s.opts.RequireMount = true
	s.system = dir // gleiche Platte: wie ein leerer Einhängepunkt
	_, err := s.List("")
	wantErr(t, err, ErrUnavailable)
	wantErr(t, s.Mkdir("", "neu"), ErrUnavailable)
	wantErr(t, s.Delete("a.txt", true), ErrUnavailable)
	_, _, err = s.StartUpload(1, Upload{Name: "x", Size: 1})
	wantErr(t, err, ErrUnavailable)
	if items, _ := os.ReadDir(dir); len(items) != 1 {
		t.Errorf("es wurde geschrieben: %v", items)
	}
	s.system = "/proc" // sicher eine andere
	if err := s.Mkdir("", "neu"); err != nil {
		t.Error(err)
	}
	s.opts.Path = filepath.Join(dir, "fehlt")
	_, err = s.List("")
	wantErr(t, err, ErrUnavailable)
}

func TestReadOnly(t *testing.T) {
	s, _ := newStore(t, "a.txt")
	s.opts.Writable = false
	want(t, s.names(t, ""), "a.txt")
	wantErr(t, s.Mkdir("", "neu"), ErrReadOnly)
	wantErr(t, s.Delete("a.txt", true), ErrReadOnly)
	_, err := s.Rename("a.txt", "b.txt", true)
	wantErr(t, err, ErrReadOnly)
	_, _, err = s.StartUpload(1, Upload{Name: "x", Size: 1})
	wantErr(t, err, ErrReadOnly)
}

func TestRenameAndMove(t *testing.T) {
	s, _ := newStore(t, "a.tar.gz", "b.txt", "Ordner/b.txt", "Ordner/Innen/", "Ordner.v1/", "Ziel/Ordner.v1/")
	_, err := s.Rename("a.tar.gz", "b.txt", false)
	wantErr(t, err, fs.ErrExist)
	for _, name := range []string{"", ".", "..", "x/y", ".versteckt", "a:b", "Ende.", " x", "x\n"} {
		_, err := s.Rename("b.txt", name, false)
		wantErr(t, err, ErrName)
	}
	if _, err := s.Rename("a.tar.gz", "c.gz", false); err != nil {
		t.Error(err)
	}
	if err := s.Move("b.txt", "Ordner", false); err != nil {
		t.Error(err)
	}
	want(t, s.names(t, "Ordner"), "Innen|b (2).txt|b.txt")
	if err := s.Move("Ordner.v1", "Ziel", false); err != nil {
		t.Error(err)
	}
	want(t, s.names(t, "Ziel"), "Ordner.v1|Ordner.v1 (2)")
	wantErr(t, s.Move("Ordner", "Ordner/Innen", false), ErrInsideItem)
	if err := s.Move("Ordner/b.txt", "Ordner", false); err != nil {
		t.Error(err)
	}
	want(t, s.names(t, "Ordner"), "Innen|b (2).txt|b.txt")
}

func TestProtected(t *testing.T) {
	s, _ := newStore(t, "Jellyfin/Filme/f.mkv", "Jellyfin2/x", "Videos/clip.mp4")
	wantErr(t, s.Delete("Jellyfin/Filme/f.mkv", false), ErrProtected)
	wantErr(t, s.Delete("jellyfin", false), ErrProtected)
	wantErr(t, s.Move("Jellyfin/Filme", "Videos", false), ErrProtected)
	_, err := s.Rename("Jellyfin", "x", false)
	wantErr(t, err, ErrProtected)
	if err := s.Move("Videos/clip.mp4", "Jellyfin/Filme", false); err != nil {
		t.Errorf("Hineinlegen braucht keine Rückfrage: %v", err)
	}
	if err := s.Delete("Jellyfin2/x", false); err != nil {
		t.Error(err)
	}
	if err := s.Delete("Jellyfin/Filme/f.mkv", true); err != nil {
		t.Error(err)
	}
}

func TestTrash(t *testing.T) {
	s, dir := newStore(t, "Ordner/a.txt")
	if err := s.Delete("Ordner/a.txt", false); err != nil {
		t.Fatal(err)
	}
	if err := s.Delete("Ordner", false); err != nil {
		t.Fatal(err)
	}
	want(t, s.names(t, ""), "")
	list, err := s.Trash()
	if err != nil || len(list) != 2 || list[0].Path != "Ordner" || list[1].Path != "Ordner/a.txt" {
		t.Fatal(list, err)
	}
	// Der Ordner fehlt inzwischen, am alten Platz liegt etwas Neues.
	if err := os.MkdirAll(filepath.Join(dir, "Ordner"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "Ordner/a.txt"), []byte("neu"), 0o644); err != nil {
		t.Fatal(err)
	}
	if to, err := s.Restore(list[1].ID); err != nil || to != "Ordner/a (2).txt" {
		t.Error(to, err)
	}
	wantErr(t, s.Purge("../../Ordner"), fs.ErrNotExist)
	if err := s.EmptyTrash([]string{list[0].ID}); err != nil {
		t.Error(err)
	}
	if list, _ := s.Trash(); len(list) != 0 {
		t.Error(list)
	}
	want(t, s.names(t, "Ordner"), "a (2).txt|a.txt")
}

func TestUpload(t *testing.T) {
	s, dir := newStore(t, "Filme/f.mkv")
	modified := time.Date(2024, 5, 1, 12, 0, 0, 0, time.UTC)
	u := Upload{Dir: "Filme", Name: "f.mkv", Size: 10, Modified: modified.UnixMilli()}
	id, offset, err := s.StartUpload(1, u)
	if err != nil || offset != 0 {
		t.Fatal(offset, err)
	}
	// Die Verbindung bricht nach vier Bytes ab.
	broken := io.MultiReader(strings.NewReader("0123"), iotest.ErrReader(io.ErrUnexpectedEOF))
	if now, _, err := s.Append(id, 0, broken); err == nil || now != 4 {
		t.Fatal(now, err)
	}
	want(t, s.names(t, "Filme"), "f.mkv")
	if again, offset, err := s.StartUpload(1, u); err != nil || again != id || offset != 4 {
		t.Fatal(again, offset, err)
	}
	if now, _, err := s.Append(id, 0, strings.NewReader("0123")); !errors.Is(err, ErrOffset) || now != 4 {
		t.Error(now, err)
	}
	// Zu viele Daten werden abgeschnitten, vorhandene Dateien nicht ersetzt.
	now, final, err := s.Append(id, 4, strings.NewReader("456789zuviel"))
	if err != nil || now != 10 || final != "Filme/f (2).mkv" {
		t.Fatal(now, final, err)
	}
	content, _ := os.ReadFile(filepath.Join(dir, final))
	want(t, string(content), "0123456789")
	if info, _ := os.Stat(filepath.Join(dir, final)); !info.ModTime().Equal(modified) {
		t.Errorf("Datum: %v", info.ModTime())
	}
	if left, _ := os.ReadDir(filepath.Join(dir, uploadsDir)); len(left) != 0 {
		t.Errorf("übrig: %v", left)
	}
}

func TestUploadLimits(t *testing.T) {
	s, dir := newStore(t)
	s.opts.MaxUpload = 1 << 50
	_, _, err := s.StartUpload(1, Upload{Name: "x", Size: 1<<50 + 1})
	wantErr(t, err, ErrTooLarge)
	_, _, err = s.StartUpload(1, Upload{Name: "x", Size: 1 << 50})
	wantErr(t, err, ErrNoSpace)
	_, _, err = s.StartUpload(1, Upload{Dir: "fehlt", Name: "x", Size: 1})
	wantErr(t, err, fs.ErrNotExist)

	id, _, err := s.StartUpload(1, Upload{Name: "leer"})
	if err != nil {
		t.Fatal(err)
	}
	s.uploads.lock(id)
	_, _, err = s.Append(id, 0, strings.NewReader(""))
	wantErr(t, err, ErrBusy)
	s.uploads.unlock(id)
	if _, final, err := s.Append(id, 0, strings.NewReader("")); err != nil || final != "leer" {
		t.Error(final, err)
	}

	old, _, _ := s.StartUpload(1, Upload{Name: "alt", Size: 5})
	past := time.Now().Add(-uploadsKept - time.Hour)
	if err := os.Chtimes(filepath.Join(dir, infoFile(old)), past, past); err != nil {
		t.Fatal(err)
	}
	fresh, _, _ := s.StartUpload(1, Upload{Name: "neu", Size: 5})
	items, _ := os.ReadDir(filepath.Join(dir, uploadsDir))
	if len(items) != 1 || !slices.ContainsFunc(items, func(e fs.DirEntry) bool { return strings.HasPrefix(e.Name(), fresh) }) {
		t.Errorf("Uploads: %v", items)
	}
	if err := s.CancelUpload(fresh); err != nil {
		t.Error(err)
	}
}
