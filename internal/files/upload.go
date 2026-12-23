package files

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"strings"
	"sync"
	"time"

	"golang.org/x/sys/unix"
)

const (
	uploadsDir   = internalDir + "/uploads"
	uploadsKept  = 7 * 24 * time.Hour // so lange lässt sich ein Upload fortsetzen
	reservedFree = 100 << 20          // bleibt auf der Platte immer frei
)

var (
	// ErrBusy: An diesem Upload wird gerade geschrieben.
	ErrBusy = errors.New("Upload läuft bereits")
	// ErrOffset: Der Browser setzt an der falschen Stelle an.
	ErrOffset = errors.New("Upload an falscher Stelle fortgesetzt")
)

// Upload beschreibt eine Datei, die gerade hochgeladen wird. Die Daten liegen
// bis zum Schluss versteckt; niemand öffnet so aus Versehen eine halbe Datei.
type Upload struct {
	Dir      string `json:"dir"`
	Name     string `json:"name"`
	Size     int64  `json:"size"`
	Modified int64  `json:"modified"` // Millisekunden seit 1970, aus dem Browser
}

// id hängt nur von der Datei und ihrem Ziel ab. Wählt man nach einem Abbruch
// dieselbe Datei noch einmal, geht es deshalb dort weiter.
func (u Upload) id(userID int64) string {
	sum := sha256.Sum256(fmt.Appendf(nil, "%d\x00%s\x00%s\x00%d\x00%d", userID, u.Dir, u.Name, u.Size, u.Modified))
	return hex.EncodeToString(sum[:16])
}

// uploadLocks verhindert, dass zwei Verbindungen in dieselbe Datei schreiben.
type uploadLocks struct {
	mu     sync.Mutex
	active map[string]bool
}

func (l *uploadLocks) lock(id string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.active[id] {
		return false
	}
	if l.active == nil {
		l.active = map[string]bool{}
	}
	l.active[id] = true
	return true
}

func (l *uploadLocks) unlock(id string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.active, id)
}

func dataFile(id string) string { return path.Join(uploadsDir, id+".part") }
func infoFile(id string) string { return path.Join(uploadsDir, id+".json") }

// StartUpload beginnt einen Upload oder findet einen abgebrochenen wieder.
// offset sagt, wie viel davon schon da ist.
func (s *Store) StartUpload(userID int64, u Upload) (id string, offset int64, err error) {
	if u.Dir, err = cleanPath(u.Dir); err != nil {
		return "", 0, err
	}
	if err := checkName(u.Name); err != nil {
		return "", 0, err
	}
	if u.Size < 0 {
		return "", 0, ErrName
	}
	if s.opts.MaxUpload > 0 && u.Size > s.opts.MaxUpload {
		return "", 0, ErrTooLarge
	}
	root, err := s.open(true)
	if err != nil {
		return "", 0, err
	}
	defer root.Close()
	if info, err := root.Stat(osPath(u.Dir)); err != nil {
		return "", 0, err
	} else if !info.IsDir() {
		return "", 0, fs.ErrNotExist
	}
	if err := root.MkdirAll(uploadsDir, 0o777); err != nil {
		return "", 0, err
	}
	s.removeStale(root)

	id = u.id(userID)
	if info, err := root.Stat(dataFile(id)); err == nil {
		offset = info.Size()
	} else if !errors.Is(err, fs.ErrNotExist) {
		return "", 0, err
	}
	if err := checkSpace(root, u.Size-offset); err != nil {
		return "", 0, err
	}
	content, err := json.Marshal(u)
	if err != nil {
		return "", 0, err
	}
	return id, offset, root.WriteFile(infoFile(id), content, 0o666)
}

func checkSpace(root *os.Root, needed int64) error {
	free, err := space(root)
	if err == nil && needed > 0 && free.Free < needed+reservedFree {
		return ErrNoSpace
	}
	return err
}

// removeStale entfernt vergessene Uploads. Das geschieht nur nebenbei; ein
// Fehler dabei soll den neuen nicht aufhalten.
func (s *Store) removeStale(root *os.Root) {
	items, _ := readDir(root, uploadsDir)
	newest := map[string]time.Time{}
	for _, item := range items {
		id, _, _ := strings.Cut(item.Name(), ".")
		if info, err := item.Info(); err == nil && info.ModTime().After(newest[id]) {
			newest[id] = info.ModTime()
		}
	}
	for id, modified := range newest {
		if time.Since(modified) > uploadsKept && s.uploads.lock(id) {
			_ = root.Remove(dataFile(id))
			_ = root.Remove(infoFile(id))
			s.uploads.unlock(id)
		}
	}
}

// Append hängt den nächsten Abschnitt an. Ist die Datei vollständig, landet sie
// an ihrem Ziel und final ist ihr Pfad, sonst ist final leer. Bricht die
// Verbindung ab, bleibt das bis dahin Empfangene erhalten.
func (s *Store) Append(id string, offset int64, body io.Reader) (now int64, final string, err error) {
	if !validID(id) {
		return 0, "", fs.ErrNotExist
	}
	if !s.uploads.lock(id) {
		return 0, "", ErrBusy
	}
	defer s.uploads.unlock(id)
	root, err := s.open(true)
	if err != nil {
		return 0, "", err
	}
	defer root.Close()
	content, err := root.ReadFile(infoFile(id))
	if err != nil {
		return 0, "", err
	}
	var u Upload
	if err := json.Unmarshal(content, &u); err != nil {
		return 0, "", err
	}
	if u.Dir, err = cleanPath(u.Dir); err != nil {
		return 0, "", err
	}
	if err := checkName(u.Name); err != nil {
		return 0, "", err
	}

	now, err = appendTo(root, id, u.Size, offset, body)
	if err != nil || now < u.Size {
		return now, "", err
	}
	modified := time.UnixMilli(u.Modified)
	if u.Modified > 0 && modified.Before(time.Now()) {
		_ = root.Chtimes(dataFile(id), modified, modified) // nur schöner, nicht nötig
	}
	final, err = place(root, dataFile(id), u.Dir, u.Name)
	if err != nil {
		return now, "", err
	}
	_ = root.Remove(infoFile(id))
	return now, final, nil
}

func appendTo(root *os.Root, id string, size, offset int64, body io.Reader) (int64, error) {
	f, err := root.OpenFile(dataFile(id), os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o666)
	if err != nil {
		return 0, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return 0, err
	}
	now := info.Size()
	if now != offset || now > size {
		return now, ErrOffset
	}
	n, err := io.Copy(f, io.LimitReader(body, size-now))
	now += n
	if errors.Is(err, unix.ENOSPC) {
		return now, ErrNoSpace
	}
	if err != nil {
		return now, err
	}
	if now == size {
		// Eine USB-Platte wird auch mal abgezogen: erst sichern, dann melden.
		if err := f.Sync(); err != nil {
			return now, err
		}
	}
	return now, f.Close()
}

// CancelUpload verwirft einen angefangenen Upload.
func (s *Store) CancelUpload(id string) error {
	if !validID(id) {
		return fs.ErrNotExist
	}
	if !s.uploads.lock(id) {
		return ErrBusy
	}
	defer s.uploads.unlock(id)
	root, err := s.open(true)
	if err != nil {
		return err
	}
	defer root.Close()
	for _, name := range []string{dataFile(id), infoFile(id)} {
		if err := root.Remove(name); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
	}
	return nil
}
