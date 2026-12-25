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
	// ErrNameTaken heißt: Der Namen vom Anbieter trägt hier schon ein eigenes
	// Konto. Der Name allein ist kein Beweis für die Person dahinter – das
	// Konto wird erst über VerbindeOIDC verbunden, nachdem die Person das
	// Konto-Passwort oder eine angemeldete Sitzung vorgewiesen hat.
	ErrNameTaken = errors.New("Name schon in Benutzung")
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

// VerifyPassword prüft Name und Passwort und gibt die Kennung der Person
// zurück, ohne eine Sitzung anzulegen. So kann der Verbingungsweg beim
// Anbieter prüfen, dass wirklich die Person selbst am eigenen Konto sitzt.
func (s *Service) VerifyPassword(ctx context.Context, name, password string) (int64, error) {
	var id int64
	hash := s.dummyHash
	err := s.db.QueryRowContext(ctx,
		"SELECT id, password_hash FROM users WHERE name = ?", strings.TrimSpace(name)).Scan(&id, &hash)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return 0, err
	}
	if id == 0 || bcrypt.CompareHashAndPassword(hash, []byte(password)) != nil {
		return 0, ErrInvalidLogin
	}
	return id, nil
}

// Login prüft die Zugangsdaten und legt eine Sitzung an. Das zurückgegebene
// Token gehört ins Cookie; gespeichert wird nur sein Hash.
func (s *Service) Login(ctx context.Context, name, password string) (token string, err error) {
	id, err := s.VerifyPassword(ctx, name, password)
	if err != nil {
		return "", err
	}
	return s.newSession(ctx, id)
}

// LoginOIDC legt eine Sitzung für jemanden an, der beim externen Anbieter
// (OpenID Connect) angemeldet ist. Wiedererkannt wird über die beständige
// sub. Gibt es zu dem Anbieterkonto noch keinen Zugriff, entsteht ein
// Benutzer unter dem Namen vom Anbieter. Trägt der Namen aber schon ein
// bestehendes Konto, gibt es ErrNameTaken: Der Anbietername allein beweist
// nicht, dass dieselbe Person dahintersteckt – sonst käme jemand mit dem
// Anbieterkonto ANNA direkt im lokalen Konto anna an. Verbunden wird so ein
// Konto erst über VerbindeOIDC. Der id_token bleibt an der Sitzung liegen,
// damit die Abmeldung beim Anbieter gezeigt werden kann.
func (s *Service) LoginOIDC(ctx context.Context, subject, name, idToken string) (string, error) {
	subject = strings.TrimSpace(subject)
	name = strings.TrimSpace(name)
	if subject == "" || name == "" {
		return "", ErrInvalidLogin
	}

	var id int64
	err := s.db.QueryRowContext(ctx, "SELECT id FROM users WHERE oidc_subject = ?", subject).Scan(&id)
	if err == nil {
		return s.newSessionToken(ctx, id, idToken)
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return "", err
	}

	// Zu dem Anbieterkonto gibt es noch keinen Zugriff.
	err = s.db.QueryRowContext(ctx, "SELECT id FROM users WHERE name = ?", name).Scan(&id)
	if !errors.Is(err, sql.ErrNoRows) {
		if err != nil {
			return "", err
		}
		return "", ErrNameTaken
	}

	// Neuer Benutzer: das Passwort gehört dem Anbieter, hier steht nur
	// ein Zufallswert, den niemand bei der lokalen Anmeldung nutzen kann.
	hash, err := bcrypt.GenerateFromPassword([]byte(rand.Text()), bcrypt.DefaultCost)
	if err != nil {
		return "", err
	}
	res, err := s.db.ExecContext(ctx,
		"INSERT INTO users (name, password_hash, oidc_subject) VALUES (?, ?, ?) ON CONFLICT (name) DO NOTHING",
		name, string(hash), subject)
	if err != nil {
		return "", err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return "", err
	}
	if n == 0 {
		// Inzwischen hat jemand den Namen bekommen – ob die Person zu dem
		// Konto gehört, prüft erst VerbindeOIDC.
		return "", ErrNameTaken
	}
	if id, err = res.LastInsertId(); err != nil {
		return "", err
	}
	return s.newSessionToken(ctx, id, idToken)
}

// VerbindeOIDC hängt das Anbieterkonto an das Konto mit der Kennung und legt
// eine Sitzung an. Die Aufrufer müssen vorher geprüft haben, dass die Person
// selbst am Steuer sitzt – mit dem Passwort des Kontos oder einer Sitzung,
// die schon angemeldet ist. Ein Konto, das an ein anderes Anbieterkonto
// hängt, bleibt zu.
func (s *Service) VerbindeOIDC(ctx context.Context, subject string, userID int64, idToken string) (string, error) {
	if userID == 0 || strings.TrimSpace(subject) == "" {
		return "", ErrInvalidLogin
	}
	return s.verbinden(ctx, subject, userID, idToken)
}

// verbinden hängt ein Konto an das Anbieterkonto. Ein Konto, das schon an ein
// anderes Anbieterkonto hängt, bleibt zu – das verhindert Verwechslung.
func (s *Service) verbinden(ctx context.Context, subject string, id int64, idToken string) (string, error) {
	res, err := s.db.ExecContext(ctx,
		"UPDATE users SET oidc_subject = ? WHERE id = ? AND oidc_subject IS NULL", subject, id)
	if err != nil {
		return "", err
	}
	if n, err := res.RowsAffected(); err != nil {
		return "", err
	} else if n == 0 {
		return "", ErrInvalidLogin
	}
	return s.newSessionToken(ctx, id, idToken)
}

// newSession legt eine Sitzung für einen Benutzer an. Abgelaufene Sitzungen
// räumt sie dabei auf, das erspart einen Hintergrundjob.
func (s *Service) newSession(ctx context.Context, userID int64) (string, error) {
	return s.newSessionToken(ctx, userID, "")
}

// newSessionToken legt eine Sitzung an und merkt sich den id_token des
// Anbieters, falls die Anmeldung über ihn lief.
func (s *Service) newSessionToken(ctx context.Context, userID int64, idToken string) (string, error) {
	now := time.Now()
	if _, err := s.db.ExecContext(ctx, "DELETE FROM sessions WHERE expires_at <= ?", now.Unix()); err != nil {
		return "", err
	}
	token := rand.Text()
	if _, err := s.db.ExecContext(ctx, "INSERT INTO sessions (token, user_id, expires_at, id_token) VALUES (?, ?, ?, ?)",
		hashToken(token), userID, now.Add(SessionDuration).Unix(), idToken); err != nil {
		return "", err
	}
	return token, nil
}

// SessionIDToken liefert den gemerkten id_token einer Sitzung, leer, wenn es
// ihn nicht gibt (lokale Anmeldung oder Sitzungen älteren Stands).
func (s *Service) SessionIDToken(ctx context.Context, token string) (string, error) {
	var roh string
	err := s.db.QueryRowContext(ctx,
		"SELECT COALESCE(id_token, '') FROM sessions WHERE token = ? AND expires_at > ?",
		hashToken(token), time.Now().Unix()).Scan(&roh)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return roh, err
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
