package auth

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"strings"
	"time"
)

// AppPassword ist der Zugang eines einzelnen Geräts. Er gilt nur für den
// Kalender und lässt sich widerrufen, ohne das eigentliche Passwort zu ändern.
type AppPassword struct {
	ID       int64
	Name     string
	Created  time.Time
	LastUsed time.Time // null, wenn noch nie benutzt
}

// CreateAppPassword legt einen Zugang an. Das Passwort ist nur jetzt lesbar.
func (s *Service) CreateAppPassword(ctx context.Context, userID int64, name string) (string, error) {
	// 16 zufällige Zeichen (80 Bit) lassen sich nicht erraten. Deshalb genügt
	// ein schneller Hash; Kalender-Apps melden sich bei jeder Anfrage neu an.
	secret := strings.ToLower(rand.Text()[:16])
	_, err := s.db.ExecContext(ctx, "INSERT INTO app_passwords (user_id, name, hash, created_at) VALUES (?, ?, ?, ?)",
		userID, name, hashToken(secret), time.Now().Unix())
	if err != nil {
		return "", err
	}
	return secret[:4] + "-" + secret[4:8] + "-" + secret[8:12] + "-" + secret[12:], nil
}

func (s *Service) AppPasswords(ctx context.Context, userID int64) ([]AppPassword, error) {
	rows, err := s.db.QueryContext(ctx,
		"SELECT id, name, created_at, last_used_at FROM app_passwords WHERE user_id = ? ORDER BY id", userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var list []AppPassword
	for rows.Next() {
		var p AppPassword
		var created int64
		var used sql.NullInt64
		if err := rows.Scan(&p.ID, &p.Name, &created, &used); err != nil {
			return nil, err
		}
		p.Created = time.Unix(created, 0)
		if used.Valid {
			p.LastUsed = time.Unix(used.Int64, 0)
		}
		list = append(list, p)
	}
	return list, rows.Err()
}

func (s *Service) RevokeAppPassword(ctx context.Context, userID, id int64) error {
	_, err := s.db.ExecContext(ctx, "DELETE FROM app_passwords WHERE user_id = ? AND id = ?", userID, id)
	return err
}

// UserByAppPassword prüft einen Gerätezugang. Das Login-Passwort gilt hier
// absichtlich nicht.
func (s *Service) UserByAppPassword(ctx context.Context, name, password string) (User, error) {
	password = strings.ToLower(strings.NewReplacer("-", "", " ", "").Replace(password))
	var u User
	var id int64
	var used sql.NullInt64
	err := s.db.QueryRowContext(ctx, `
		SELECT users.id, users.name, app_passwords.id, app_passwords.last_used_at FROM app_passwords
		JOIN users ON users.id = app_passwords.user_id
		WHERE app_passwords.hash = ? AND users.name = ?`,
		hashToken(password), strings.TrimSpace(name)).Scan(&u.ID, &u.Name, &id, &used)
	if errors.Is(err, sql.ErrNoRows) {
		return User{}, ErrInvalidLogin
	}
	if err != nil {
		return User{}, err
	}
	// Stundengenau reicht und spart Schreibzugriffe.
	if now := time.Now().Unix(); now-used.Int64 > 3600 {
		if _, err := s.db.ExecContext(ctx, "UPDATE app_passwords SET last_used_at = ? WHERE id = ?", now, id); err != nil {
			return User{}, err
		}
	}
	return u, nil
}
