package auth

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"strings"
	"time"
)

// Level ist das Recht eines KI-Zugangs auf einen Bereich.
type Level int

const (
	NoAccess Level = iota
	ReadOnly
	ReadWrite
)

func (l Level) Valid() bool { return l >= NoAccess && l <= ReadWrite }

// AssistantAccess ist ein Zugang für ein KI-Programm. Er gilt nur für die Bereiche, die der
// Benutzer freigegeben hat, und lässt sich einzeln widerrufen.
type AssistantAccess struct {
	ID       int64
	Name     string
	Calendar Level
	Notes    Level
	LastUsed time.Time // null, wenn noch nie benutzt
}

// assistantPrefix macht den Schlüssel erkennbar, falls er irgendwo auftaucht.
const assistantPrefix = "homecloud_"

// CreateAssistantAccess legt einen Zugang an. Der Schlüssel ist nur jetzt lesbar.
func (s *Service) CreateAssistantAccess(ctx context.Context, userID int64, a AssistantAccess) (string, error) {
	token := assistantPrefix + strings.ToLower(rand.Text())
	_, err := s.db.ExecContext(ctx,
		"INSERT INTO assistant_access (user_id, name, hash, calendar, notes, created_at) VALUES (?, ?, ?, ?, ?, ?)",
		userID, a.Name, hashToken(token), a.Calendar, a.Notes, time.Now().Unix())
	return token, err
}

func (s *Service) AssistantAccesses(ctx context.Context, userID int64) ([]AssistantAccess, error) {
	rows, err := s.db.QueryContext(ctx,
		"SELECT id, name, calendar, notes, last_used_at FROM assistant_access WHERE user_id = ? ORDER BY id", userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var list []AssistantAccess
	for rows.Next() {
		var a AssistantAccess
		var used sql.NullInt64
		if err := rows.Scan(&a.ID, &a.Name, &a.Calendar, &a.Notes, &used); err != nil {
			return nil, err
		}
		if used.Valid {
			a.LastUsed = time.Unix(used.Int64, 0)
		}
		list = append(list, a)
	}
	return list, rows.Err()
}

// SetAssistantRights ändert die Rechte. Sie gelten ab der nächsten Anfrage.
func (s *Service) SetAssistantRights(ctx context.Context, userID, id int64, calendar, notes Level) error {
	_, err := s.db.ExecContext(ctx, "UPDATE assistant_access SET calendar = ?, notes = ? WHERE user_id = ? AND id = ?",
		calendar, notes, userID, id)
	return err
}

func (s *Service) RevokeAssistantAccess(ctx context.Context, userID, id int64) error {
	_, err := s.db.ExecContext(ctx, "DELETE FROM assistant_access WHERE user_id = ? AND id = ?", userID, id)
	return err
}

// UserByAssistantToken prüft den Schlüssel eines KI-Zugangs.
func (s *Service) UserByAssistantToken(ctx context.Context, token string) (User, AssistantAccess, error) {
	var u User
	var a AssistantAccess
	var used sql.NullInt64
	err := s.db.QueryRowContext(ctx, `
		SELECT users.id, users.name, c.id, c.name, c.calendar, c.notes, c.last_used_at FROM assistant_access c
		JOIN users ON users.id = c.user_id WHERE c.hash = ?`,
		hashToken(token)).Scan(&u.ID, &u.Name, &a.ID, &a.Name, &a.Calendar, &a.Notes, &used)
	if errors.Is(err, sql.ErrNoRows) {
		return User{}, AssistantAccess{}, ErrInvalidLogin
	}
	if err != nil {
		return User{}, AssistantAccess{}, err
	}
	// Stundengenau reicht und spart Schreibzugriffe.
	if now := time.Now().Unix(); now-used.Int64 > 3600 {
		if _, err := s.db.ExecContext(ctx, "UPDATE assistant_access SET last_used_at = ? WHERE id = ?", now, a.ID); err != nil {
			return User{}, AssistantAccess{}, err
		}
	}
	return u, a, nil
}
