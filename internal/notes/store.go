// Package notes speichert Notizen in Markdown.
package notes

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"regexp"
	"strings"
	"time"
)

// PostitTitle ist der Name der Notiz, die das Postit-Widget zeigt.
const PostitTitle = "Postit"

// ErrConflict: Die Notiz wurde inzwischen geändert, oder es gibt das Postit schon.
var ErrConflict = errors.New("Notiz wurde inzwischen geändert")

type Note struct {
	ID      int64
	Title   string
	Body    string
	Pinned  bool
	Updated time.Time
}

// OwnTitle ist der Titel, sofern er nicht nur aus der ersten Textzeile stammt.
// Sonst stünde er in der Notiz doppelt und bliebe beim Bearbeiten veraltet stehen.
// Der Name des Postits ist immer ein eigener, sonst ginge er beim Schreiben verloren.
func (n Note) OwnTitle() string {
	if n.Title == TitleFromBody(n.Body) && !n.IsPostit() {
		return ""
	}
	return n.Title
}

func (n Note) IsPostit() bool { return strings.EqualFold(n.Title, PostitTitle) }

// Base kennzeichnet den Stand von Titel und Text. Der Browser schickt ihn beim
// Speichern mit; so fällt auf, wenn die Notiz woanders geändert wurde.
func (n Note) Base() string {
	sum := sha256.Sum256([]byte(n.Title + "\x00" + n.Body))
	return hex.EncodeToString(sum[:8])
}

// WithBody liefert die Notiz mit neuem Text. Ein Titel, der aus der ersten
// Zeile stammt, zieht mit.
func (n Note) WithBody(body string) Note {
	if n.OwnTitle() == "" {
		n.Title = TitleFromBody(body)
	}
	n.Body = body
	return n
}

// listPrefix sind Listen- und Überschriftzeichen am Zeilenanfang.
var listPrefix = regexp.MustCompile(`^(?:[#>\-*+\s]|\d+[.)]\s|\[[ xX]\]\s)+`)

// inlineMarks sind die Zeichen der Werkzeugleiste; im Titel stören sie nur.
var inlineMarks = strings.NewReplacer("**", "", "~~", "", "==", "")

// TitleFromBody macht aus der ersten Textzeile einen Titel.
func TitleFromBody(body string) string {
	const maxLength = 60
	line, _, _ := strings.Cut(strings.TrimSpace(body), "\n")
	title := []rune(strings.TrimSpace(listPrefix.ReplaceAllString(inlineMarks.Replace(line)+" ", "")))
	if len(title) > maxLength {
		return string(title[:maxLength]) + "…"
	}
	if len(title) == 0 && line != "" {
		return "Ohne Titel" // etwa eine Notiz, die mit einer Trennlinie beginnt
	}
	return string(title)
}

type Store struct{ db *sql.DB }

func NewStore(db *sql.DB) *Store { return &Store{db} }

const selectNotes = "SELECT id, title, body, pinned, updated_at FROM notes WHERE user_id = ?"

func scan(row interface{ Scan(...any) error }) (Note, error) {
	var n Note
	var updated int64
	err := row.Scan(&n.ID, &n.Title, &n.Body, &n.Pinned, &updated)
	n.Updated = time.Unix(updated, 0)
	return n, err
}

// List liefert alle Notizen, angeheftete und neue zuerst.
func (s *Store) List(ctx context.Context, userID int64) ([]Note, error) {
	rows, err := s.db.QueryContext(ctx, selectNotes+" ORDER BY pinned DESC, updated_at DESC, id DESC", userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var list []Note
	for rows.Next() {
		item, err := scan(rows)
		if err != nil {
			return nil, err
		}
		list = append(list, item)
	}
	return list, rows.Err()
}

// Get lädt eine Notiz, sofern sie dem Benutzer gehört, sonst sql.ErrNoRows.
func (s *Store) Get(ctx context.Context, userID, id int64) (Note, error) {
	return scan(s.db.QueryRowContext(ctx, selectNotes+" AND id = ?", userID, id))
}

// Postit lädt die Notiz des Postit-Widgets.
func (s *Store) Postit(ctx context.Context, userID int64) (Note, error) {
	return scan(s.db.QueryRowContext(ctx,
		selectNotes+" AND title = ? COLLATE NOCASE ORDER BY id LIMIT 1", userID, PostitTitle))
}

// Create legt eine Notiz an. Mit once darf es den Titel noch nicht geben: Das
// Postit gibt es nur einmal, auch wenn zwei leere Blätter offen waren.
func (s *Store) Create(ctx context.Context, userID int64, n Note, once bool) (Note, error) {
	n.Updated = time.Now()
	res, err := s.db.ExecContext(ctx, `
		INSERT INTO notes (user_id, title, body, updated_at)
		SELECT ?1, ?2, ?3, ?4
		WHERE NOT ?5 OR NOT EXISTS (SELECT 1 FROM notes WHERE user_id = ?1 AND title = ?2 COLLATE NOCASE)`,
		userID, n.Title, n.Body, n.Updated.Unix(), once)
	if err := changed(res, err); err != nil {
		return Note{}, err
	}
	n.ID, err = res.LastInsertId()
	return n, err
}

// Update ersetzt Titel und Text von saved, sofern niemand dazwischenkam.
func (s *Store) Update(ctx context.Context, saved, to Note) (Note, error) {
	saved.Updated = time.Now()
	res, err := s.db.ExecContext(ctx,
		"UPDATE notes SET title = ?, body = ?, updated_at = ? WHERE id = ? AND title = ? AND body = ?",
		to.Title, to.Body, saved.Updated.Unix(), saved.ID, saved.Title, saved.Body)
	if err := changed(res, err); err != nil {
		return Note{}, err
	}
	saved.Title, saved.Body = to.Title, to.Body
	return saved, nil
}

func changed(res sql.Result, err error) error {
	if err != nil {
		return err
	}
	if count, err := res.RowsAffected(); err != nil {
		return err
	} else if count == 0 {
		return ErrConflict
	}
	return nil
}
