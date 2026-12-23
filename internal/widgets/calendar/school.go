package calendar

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

const (
	schoolFreshFor   = 30 * 24 * time.Hour // Ferien ändern sich selten
	schoolRetryAfter = 10 * time.Minute    // Pause nach einem Fehler
)

// vacation sind Schulferien; Start und End zählen beide mit.
type vacation struct {
	Name  string `json:"name"`
	Start string `json:"start"` // 2026-12-23
	End   string `json:"end"`
}

func (v vacation) contains(t time.Time) bool {
	d := t.Format(time.DateOnly)
	return v.Start <= d && d <= v.End
}

// schoolClient holt Schulferien von OpenHolidays. Berechnen lassen sie sich
// nicht, die Länder legen sie einzeln fest. Der Dienst erfährt nur Bundesland
// und Jahr.
type schoolClient struct {
	db   *sql.DB
	http *http.Client
	url  string

	mu     sync.Mutex
	failed map[string]time.Time
}

func newSchoolClient(db *sql.DB) *schoolClient {
	return &schoolClient{
		db: db, http: &http.Client{Timeout: 5 * time.Second},
		url: "https://openholidaysapi.org/SchoolHolidays", failed: map[string]time.Time{},
	}
}

// year liefert die Ferien eines Jahres. Ohne Verbindung kommt der letzte
// bekannte Stand, notfalls gar nichts: Der Kalender funktioniert auch ohne.
func (c *schoolClient) year(ctx context.Context, state string, year int) ([]vacation, error) {
	now := time.Now()
	if year < now.Year()-2 || year > now.Year()+3 {
		return nil, nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	key := fmt.Sprintf("school:%s:%d", state, year)
	var value string
	var expires int64
	var known []vacation
	err := c.db.QueryRowContext(ctx, "SELECT value, expires_at FROM cache WHERE key = ?", key).Scan(&value, &expires)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	if err == nil && json.Unmarshal([]byte(value), &known) == nil && now.Unix() < expires {
		return known, nil
	}
	if now.Sub(c.failed[key]) < schoolRetryAfter {
		return known, nil
	}
	// Der Abruf nützt auch anderen Tabs und läuft deshalb zu Ende.
	ctx = context.WithoutCancel(ctx)
	fetched, err := c.fetch(ctx, state, year)
	if err != nil {
		slog.Warn("Schulferien nicht abrufbar", "err", err)
		c.failed[key] = now
		return known, nil
	}
	delete(c.failed, key)
	b, err := json.Marshal(fetched)
	if err != nil {
		return nil, err
	}
	_, err = c.db.ExecContext(ctx, `INSERT INTO cache (key, value, expires_at) VALUES (?, ?, ?)
		ON CONFLICT (key) DO UPDATE SET value = excluded.value, expires_at = excluded.expires_at`,
		key, string(b), now.Add(schoolFreshFor).Unix())
	return fetched, err
}

func (c *schoolClient) fetch(ctx context.Context, state string, year int) ([]vacation, error) {
	query := url.Values{
		"countryIsoCode": {"DE"}, "subdivisionCode": {"DE-" + state}, "languageIsoCode": {"DE"},
		"validFrom": {fmt.Sprintf("%d-01-01", year)}, "validTo": {fmt.Sprintf("%d-12-31", year)},
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.url+"?"+query.Encode(), nil)
	if err != nil {
		return nil, err
	}
	res, err := c.http.Do(req)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("OpenHolidays antwortet mit %s", res.Status)
	}
	type label struct{ Text string }
	var answer []struct {
		StartDate, EndDate string
		Name, Comment      []label
		Groups             []struct{ Code string }
	}
	if err := json.NewDecoder(io.LimitReader(res.Body, 1<<20)).Decode(&answer); err != nil {
		return nil, err
	}
	list := []vacation{}
	for _, a := range answer {
		// Abweichungen für Berufsschulen (MV) und Inseln (SH) auslassen
		if len(a.Name) == 0 || len(a.Groups) == 1 && strings.HasSuffix(a.Groups[0].Code, "-BBS") ||
			len(a.Comment) > 0 && strings.Contains(a.Comment[0].Text, "Inseln") {
			continue
		}
		_, errStart := time.Parse(time.DateOnly, a.StartDate)
		_, errEnd := time.Parse(time.DateOnly, a.EndDate)
		if errStart != nil || errEnd != nil {
			return nil, errors.New("OpenHolidays: unlesbares Datum")
		}
		list = append(list, vacation{a.Name[0].Text, a.StartDate, a.EndDate})
	}
	return list, nil
}
