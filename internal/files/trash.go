package files

import (
	"crypto/rand"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path"
	"slices"
	"strings"
	"time"
)

const trashDir = internalDir + "/trash"

// Trashed ist ein gelöschtes Element. Es liegt als "item" in einem eigenen
// Ordner, daneben steht in info.json, woher es kam.
type Trashed struct {
	ID      string    `json:"-"`
	Path    string    `json:"path"`
	Dir     bool      `json:"dir"`
	Size    int64     `json:"size"` // nur bei Dateien
	Deleted time.Time `json:"deleted"`
}

func (t Trashed) Name() string { return path.Base(t.Path) }

// Delete legt p in den Papierkorb.
func (s *Store) Delete(p string, confirmed bool) error {
	p, err := cleanItem(p)
	if err != nil {
		return err
	}
	if !confirmed && s.Protected(p) {
		return ErrProtected
	}
	root, err := s.open(true)
	if err != nil {
		return err
	}
	defer root.Close()
	info, err := root.Lstat(p)
	if err != nil {
		return err
	}
	t := Trashed{Path: p, Dir: info.IsDir(), Deleted: time.Now()}
	if !t.Dir {
		t.Size = info.Size()
	}
	content, err := json.Marshal(t)
	if err != nil {
		return err
	}
	dir := path.Join(trashDir, strings.ToLower(rand.Text()))
	if err := root.MkdirAll(dir, 0o777); err != nil {
		return err
	}
	err = root.WriteFile(path.Join(dir, "info.json"), content, 0o666)
	if err == nil {
		err = renameNew(root, p, path.Join(dir, "item"))
	}
	if err != nil {
		// Nur das leere Fach entfernen; das Element liegt noch am alten Ort.
		_ = root.Remove(path.Join(dir, "info.json"))
		_ = root.Remove(dir)
	}
	return err
}

// Trash liefert den Inhalt des Papierkorbs, zuletzt Gelöschtes zuerst.
func (s *Store) Trash() ([]Trashed, error) {
	root, err := s.open(false)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	dirs, err := readDir(root, trashDir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var list []Trashed
	for _, d := range dirs {
		if t, err := readTrashed(root, d.Name()); err == nil {
			list = append(list, t)
		}
	}
	slices.SortFunc(list, func(a, b Trashed) int { return b.Deleted.Compare(a.Deleted) })
	return list, nil
}

func validID(id string) bool {
	return id != "" && !strings.ContainsFunc(id, func(r rune) bool {
		return (r < 'a' || r > 'z') && (r < '0' || r > '9')
	})
}

func readTrashed(root *os.Root, id string) (Trashed, error) {
	if !validID(id) {
		return Trashed{}, fs.ErrNotExist
	}
	content, err := root.ReadFile(path.Join(trashDir, id, "info.json"))
	if err != nil {
		return Trashed{}, err
	}
	var t Trashed
	if err := json.Unmarshal(content, &t); err != nil {
		return t, err
	}
	t.ID = id
	// Die Datei könnte über das Netzlaufwerk verändert worden sein.
	t.Path, err = cleanItem(t.Path)
	return t, err
}

// Restore legt ein Element an seinen alten Platz zurück und liefert den Pfad.
func (s *Store) Restore(id string) (string, error) {
	root, err := s.open(true)
	if err != nil {
		return "", err
	}
	defer root.Close()
	t, err := readTrashed(root, id)
	if err != nil {
		return "", err
	}
	dir := path.Dir(t.Path)
	if err := root.MkdirAll(dir, 0o777); err != nil {
		return "", err
	}
	to, err := place(root, path.Join(trashDir, id, "item"), dir, t.Name())
	if err != nil {
		return "", err
	}
	return to, root.RemoveAll(path.Join(trashDir, id))
}

// Purge löscht ein Element endgültig.
func (s *Store) Purge(id string) error {
	if !validID(id) {
		return fs.ErrNotExist
	}
	root, err := s.open(true)
	if err != nil {
		return err
	}
	defer root.Close()
	return root.RemoveAll(path.Join(trashDir, id))
}

// EmptyTrash löscht die genannten Elemente endgültig. Was nach dem Anzeigen
// noch dazukam, bleibt.
func (s *Store) EmptyTrash(ids []string) error {
	for _, id := range ids {
		if err := s.Purge(id); err != nil {
			return err
		}
	}
	return nil
}
