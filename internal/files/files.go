// Package files greift auf den freigegebenen Ordner zu. Alle Pfade sind relativ
// zu diesem Ordner; os.Root verhindert, dass jemand daraus ausbricht.
package files

import (
	"cmp"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"slices"
	"strings"
	"syscall"
	"time"
	"unicode"
	"unicode/utf8"

	"golang.org/x/sys/unix"
)

var (
	// ErrUnavailable: Der Ordner fehlt oder die Platte ist nicht eingehängt.
	ErrUnavailable = errors.New("Festplatte nicht verbunden")
	ErrReadOnly    = errors.New("Dateien sind schreibgeschützt")
	ErrProtected   = errors.New("geschützter Ordner, Bestätigung fehlt")
	ErrNoSpace     = errors.New("nicht genug freier Speicherplatz")
	ErrName        = errors.New("ungültiger Name")
	ErrInsideItem  = errors.New("ein Ordner passt nicht in sich selbst")
	ErrTooLarge    = errors.New("Datei ist zu groß")
)

// internalDir enthält Papierkorb und laufende Uploads. Er liegt auf derselben
// Platte, damit Verschieben kein Kopieren ist.
const internalDir = ".homecloud"

type Options struct {
	Path         string
	Writable     bool
	RequireMount bool
	Protected    []string
	MaxUpload    int64 // Bytes, 0: unbegrenzt
}

type Store struct {
	opts    Options
	system  string // liegt der Ordner auf derselben Platte wie dieser, fehlt die eigene
	uploads uploadLocks
}

func New(opts Options) (*Store, error) {
	for i, p := range opts.Protected {
		clean, err := cleanPath(p)
		if err != nil || clean == "" {
			return nil, fmt.Errorf("geschützter Ordner %q: %w", p, ErrName)
		}
		opts.Protected[i] = clean
	}
	return &Store{opts: opts, system: "/"}, nil
}

func (s *Store) Writable() bool { return s.opts.Writable }

// open öffnet den Ordner für genau eine Aktion. Ein dauerhaft offener zeigte
// nach dem Aus- und Einhängen der Platte noch auf den alten Stand.
func (s *Store) open(write bool) (*os.Root, error) {
	if write && !s.opts.Writable {
		return nil, ErrReadOnly
	}
	root, err := os.OpenRoot(s.opts.Path)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrUnavailable, err)
	}
	if s.opts.RequireMount {
		// Geprüft wird der schon geöffnete Ordner. Verschwindet die Platte
		// danach, schlägt das Schreiben fehl und landet nicht woanders.
		mounted := false
		if here, err := root.Stat("."); err == nil {
			if system, err := os.Stat(s.system); err == nil {
				mounted = device(here) != device(system)
			}
		}
		if !mounted {
			root.Close()
			return nil, ErrUnavailable
		}
	}
	return root, nil
}

func device(info fs.FileInfo) uint64 {
	if st, ok := info.Sys().(*syscall.Stat_t); ok {
		return uint64(st.Dev)
	}
	return 0
}

// cleanPath prüft einen Pfad aus dem Browser. "" ist der oberste Ordner.
// Verstecktes, also auch internalDir, ist nicht erreichbar.
func cleanPath(p string) (string, error) {
	p = strings.TrimPrefix(path.Clean("/"+p), "/")
	if p == "" {
		return "", nil
	}
	if strings.ContainsRune(p, 0) || !utf8.ValidString(p) {
		return "", ErrName
	}
	for i, part := range strings.Split(p, "/") {
		if hidden(part, i == 0) {
			return "", fs.ErrNotExist
		}
	}
	return p, nil
}

func cleanItem(p string) (string, error) {
	p, err := cleanPath(p)
	if err == nil && p == "" {
		err = fs.ErrNotExist
	}
	return p, err
}

func hidden(name string, top bool) bool {
	return strings.HasPrefix(name, ".") || top && name == "lost+found"
}

// checkName prüft einen neuen Namen. Was Windows nicht erlaubt, erschiene im
// Netzlaufwerk verstümmelt.
func checkName(name string) error {
	if name == "" || len(name) > 240 || !utf8.ValidString(name) || hidden(name, true) ||
		strings.ContainsAny(name, `/\:*?"<>|`) || strings.ContainsFunc(name, unicode.IsControl) ||
		strings.HasSuffix(name, ".") || strings.TrimSpace(name) != name {
		return ErrName
	}
	return nil
}

func osPath(p string) string { return cmp.Or(p, ".") }

// Protected meldet, ob eine Änderung an p einen geschützten Ordner beträfe:
// ihn selbst, etwas darin oder einen Ordner, der ihn enthält.
func (s *Store) Protected(p string) bool {
	p = strings.ToLower(p)
	for _, folder := range s.opts.Protected {
		folder = strings.ToLower(folder)
		if p == folder || strings.HasPrefix(p, folder+"/") || strings.HasPrefix(folder, p+"/") {
			return true
		}
	}
	return false
}

// InProtected meldet, ob p in einem geschützten Ordner liegt oder einer ist.
func (s *Store) InProtected(p string) bool {
	return p != "" && slices.ContainsFunc(s.opts.Protected, func(folder string) bool {
		return strings.HasPrefix(strings.ToLower(p)+"/", strings.ToLower(folder)+"/")
	})
}

type Entry struct {
	Name     string
	Path     string
	Dir      bool
	Size     int64
	Modified time.Time
}

// List liefert den Inhalt eines Ordners, Unterordner zuerst.
func (s *Store) List(dir string) ([]Entry, error) {
	dir, err := cleanPath(dir)
	if err != nil {
		return nil, err
	}
	root, err := s.open(false)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	items, err := readDir(root, osPath(dir))
	if err != nil {
		return nil, err
	}
	var list []Entry
	for _, item := range items {
		if hidden(item.Name(), dir == "") {
			continue
		}
		p := path.Join(dir, item.Name())
		// Folgt Verknüpfungen; solche nach außen fallen dabei heraus.
		info, err := root.Stat(p)
		if err != nil || !info.IsDir() && !info.Mode().IsRegular() {
			continue
		}
		list = append(list, Entry{item.Name(), p, info.IsDir(), info.Size(), info.ModTime()})
	}
	slices.SortFunc(list, func(a, b Entry) int {
		if a.Dir != b.Dir {
			if a.Dir {
				return -1
			}
			return 1
		}
		return cmp.Or(cmp.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name)), cmp.Compare(a.Name, b.Name))
	})
	return list, nil
}

func readDir(root *os.Root, dir string) ([]fs.DirEntry, error) {
	f, err := root.OpenFile(dir, os.O_RDONLY|unix.O_DIRECTORY, 0)
	if errors.Is(err, unix.ENOTDIR) {
		return nil, fs.ErrNotExist
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return f.ReadDir(-1)
}

// Open öffnet eine Datei zum Lesen.
func (s *Store) Open(p string) (*os.File, fs.FileInfo, error) {
	p, err := cleanItem(p)
	if err != nil {
		return nil, nil, err
	}
	root, err := s.open(false)
	if err != nil {
		return nil, nil, err
	}
	defer root.Close()
	// O_NONBLOCK, damit eine Pipe im Ordner nicht ewig warten lässt
	f, err := root.OpenFile(p, os.O_RDONLY|unix.O_NONBLOCK, 0)
	if err != nil {
		return nil, nil, err
	}
	info, err := f.Stat()
	if err == nil && !info.Mode().IsRegular() {
		err = fs.ErrNotExist
	}
	if err != nil {
		f.Close()
		return nil, nil, err
	}
	return f, info, nil
}

// Space ist der Speicherplatz der Platte in Bytes.
type Space struct{ Free, Total int64 }

func (s *Store) Space() (Space, error) {
	root, err := s.open(false)
	if err != nil {
		return Space{}, err
	}
	defer root.Close()
	return space(root)
}

func space(root *os.Root) (Space, error) {
	f, err := root.Open(".")
	if err != nil {
		return Space{}, err
	}
	defer f.Close()
	var st unix.Statfs_t
	if err := unix.Fstatfs(int(f.Fd()), &st); err != nil {
		return Space{}, err
	}
	size := int64(st.Bsize)
	return Space{int64(st.Bavail) * size, int64(st.Blocks) * size}, nil
}

func (s *Store) Mkdir(dir, name string) error {
	dir, err := cleanPath(dir)
	if err != nil {
		return err
	}
	if err := checkName(name); err != nil {
		return err
	}
	root, err := s.open(true)
	if err != nil {
		return err
	}
	defer root.Close()
	return root.Mkdir(path.Join(dir, name), 0o777) // die umask schränkt ein
}

// Rename ändert den Namen im selben Ordner und liefert den neuen Pfad.
func (s *Store) Rename(p, name string, confirmed bool) (string, error) {
	p, err := cleanItem(p)
	if err != nil {
		return "", err
	}
	if err := checkName(name); err != nil {
		return "", err
	}
	if !confirmed && s.Protected(p) {
		return "", ErrProtected
	}
	root, err := s.open(true)
	if err != nil {
		return "", err
	}
	defer root.Close()
	to := path.Join(path.Dir(p), name)
	if to == p {
		return p, nil
	}
	return to, renameNew(root, p, to)
}

// Move verschiebt p in den Ordner dir. Gibt es den Namen dort schon, bekommt
// es einen neuen wie "Name (2)".
func (s *Store) Move(p, dir string, confirmed bool) error {
	p, err := cleanItem(p)
	if err != nil {
		return err
	}
	dir, err = cleanPath(dir)
	if err != nil {
		return err
	}
	if !confirmed && s.Protected(p) {
		return ErrProtected
	}
	if osPath(dir) == path.Dir(p) {
		return nil // liegt schon dort
	}
	if strings.HasPrefix(dir+"/", p+"/") {
		return ErrInsideItem
	}
	root, err := s.open(true)
	if err != nil {
		return err
	}
	defer root.Close()
	_, err = place(root, p, dir, path.Base(p))
	return err
}

// place verschiebt from nach dir/name, notfalls unter einem freien Namen.
func place(root *os.Root, from, dir, name string) (string, error) {
	ext := path.Ext(name)
	if info, err := root.Lstat(from); err != nil {
		return "", err
	} else if info.IsDir() {
		ext = ""
	}
	for n := 1; ; n++ {
		target := name
		if n > 1 {
			target = fmt.Sprintf("%s (%d)%s", strings.TrimSuffix(name, ext), n, ext)
		}
		to := path.Join(dir, target)
		err := renameNew(root, from, to)
		if !errors.Is(err, fs.ErrExist) || n == 1000 {
			return to, err
		}
	}
}

// renameNew benennt um, ohne etwas zu überschreiben. Das prüft das
// Betriebssystem selbst, sonst könnte Samba genau dazwischenkommen.
func renameNew(root *os.Root, from, to string) error {
	fromDir, err := root.Open(path.Dir(from))
	if err != nil {
		return err
	}
	defer fromDir.Close()
	toDir, err := root.Open(path.Dir(to))
	if err != nil {
		return err
	}
	defer toDir.Close()
	fromFD, toFD := int(fromDir.Fd()), int(toDir.Fd())
	err = unix.Renameat2(fromFD, path.Base(from), toFD, path.Base(to), unix.RENAME_NOREPLACE)
	if errors.Is(err, unix.EINVAL) || errors.Is(err, unix.ENOSYS) || errors.Is(err, unix.ENOTSUP) {
		// Manche Dateisysteme (z. B. NTFS) kennen das nicht.
		if _, err := root.Lstat(to); err == nil {
			return fs.ErrExist
		} else if !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		err = unix.Renameat(fromFD, path.Base(from), toFD, path.Base(to))
	}
	if errors.Is(err, unix.EINVAL) {
		return ErrInsideItem
	}
	return err
}
