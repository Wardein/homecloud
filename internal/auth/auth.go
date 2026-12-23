// Package auth verwaltet Benutzer, Passwörter und Sitzungen.
package auth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"

	"golang.org/x/crypto/bcrypt"
)

const (
	SessionDuration   = 30 * 24 * time.Hour
	minPasswordLength = 8
)

var (
	// ErrInvalidLogin verrät absichtlich nicht, ob Name oder Passwort falsch war.
	ErrInvalidLogin = errors.New("Name oder Passwort falsch")
	ErrNoSession    = errors.New("keine gültige Sitzung")
)

type User struct {
	ID   int64
	Name string
}

type Service struct {
	db *sql.DB
	// dummyHash wird bei unbekannten Namen geprüft, damit die Antwortzeit nicht
	// verrät, welche Benutzer es gibt.
	dummyHash []byte
}

func New(db *sql.DB) (*Service, error) {
	dummyHash, err := bcrypt.GenerateFromPassword([]byte(rand.Text()), bcrypt.DefaultCost)
	if err != nil {
		return nil, err
	}
	return &Service{db: db, dummyHash: dummyHash}, nil
}

func (s *Service) CreateUser(ctx context.Context, name, password string) error {
	name = strings.TrimSpace(name)
	if name == "" {
		return errors.New("der Name darf nicht leer sein")
	}
	if len([]rune(password)) < minPasswordLength {
		return fmt.Errorf("das Passwort braucht mindestens %d Zeichen", minPasswordLength)
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.DefaultCost)
	if errors.Is(err, bcrypt.ErrPasswordTooLong) {
		return errors.New("das Passwort ist zu lang (höchstens 72 Bytes)")
	}
	if err != nil {
		return err
	}
	res, err := s.db.ExecContext(ctx,
		"INSERT INTO users (name, password_hash) VALUES (?, ?) ON CONFLICT (name) DO NOTHING", name, string(hash))
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil {
		return err
	} else if n == 0 {
		return fmt.Errorf("Benutzer %q gibt es schon", name)
	}
	return nil
}

// Login prüft die Zugangsdaten und legt eine Sitzung an. Das zurückgegebene
// Token gehört ins Cookie; gespeichert wird nur sein Hash.
func (s *Service) Login(ctx context.Context, name, password string) (token string, err error) {
	var id int64
	hash := s.dummyHash
	err = s.db.QueryRowContext(ctx,
		"SELECT id, password_hash FROM users WHERE name = ?", strings.TrimSpace(name)).Scan(&id, &hash)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return "", err
	}
	if bcrypt.CompareHashAndPassword(hash, []byte(password)) != nil || id == 0 {
		return "", ErrInvalidLogin
	}

	// Abgelaufene Sitzungen hier aufräumen erspart einen Hintergrundjob.
	now := time.Now()
	if _, err := s.db.ExecContext(ctx, "DELETE FROM sessions WHERE expires_at <= ?", now.Unix()); err != nil {
		return "", err
	}
	token = rand.Text()
	_, err = s.db.ExecContext(ctx, "INSERT INTO sessions (token, user_id, expires_at) VALUES (?, ?, ?)",
		hashToken(token), id, now.Add(SessionDuration).Unix())
	if err != nil {
		return "", err
	}
	return token, nil
}

// UserBySession liefert den Benutzer zum Cookie-Token oder ErrNoSession.
func (s *Service) UserBySession(ctx context.Context, token string) (User, error) {
	var u User
	err := s.db.QueryRowContext(ctx, `
		SELECT users.id, users.name FROM sessions
		JOIN users ON users.id = sessions.user_id
		WHERE sessions.token = ? AND sessions.expires_at > ?`,
		hashToken(token), time.Now().Unix()).Scan(&u.ID, &u.Name)
	if errors.Is(err, sql.ErrNoRows) {
		return User{}, ErrNoSession
	}
	return u, err
}

func (s *Service) Logout(ctx context.Context, token string) error {
	_, err := s.db.ExecContext(ctx, "DELETE FROM sessions WHERE token = ?", hashToken(token))
	return err
}

func hashToken(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}
