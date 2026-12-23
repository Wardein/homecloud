package weather

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"sync"
	"time"
)

const (
	freshFor   = 30 * time.Minute // so lange gilt eine Vorhersage als aktuell
	usableFor  = 12 * time.Hour   // so lange hilft sie aus, wenn der Dienst ausfällt
	retryAfter = time.Minute      // Pause nach einem Fehler
)

// place ist zugleich die gespeicherte Einstellung einer Instanz.
type place struct {
	Name      string  `json:"name"`
	Latitude  float64 `json:"latitude"`
	Longitude float64 `json:"longitude"`
	Region    string  `json:"-"` // nur in der Ortssuche
}

// forecast ist die Antwort von Open-Meteo, soweit sie gebraucht wird.
type forecast struct {
	UTCOffset int `json:"utc_offset_seconds"`
	Current   struct {
		Temp     float64 `json:"temperature_2m"`
		Apparent float64 `json:"apparent_temperature"`
		Code     int     `json:"weather_code"`
		IsDay    int     `json:"is_day"`
	} `json:"current"`
	Daily struct {
		Date []string  `json:"time"`
		Code []int     `json:"weather_code"`
		Max  []float64 `json:"temperature_2m_max"`
		Min  []float64 `json:"temperature_2m_min"`
		// Fehlt der Wert, steht dort null.
		Rain []*float64 `json:"precipitation_probability_max"`
		// Ortszeit, z. B. "2026-12-23T08:36"; fehlt in älteren Einträgen des
		// Zwischenspeichers.
		Sunrise []string `json:"sunrise"`
		Sunset  []string `json:"sunset"`
	} `json:"daily"`
}

func (f forecast) valid() bool {
	n := len(f.Daily.Date)
	return n > 0 && len(f.Daily.Code) == n && len(f.Daily.Max) == n && len(f.Daily.Min) == n && len(f.Daily.Rain) == n
}

// client fragt Open-Meteo ab und merkt sich Vorhersagen in der Datenbank.
type client struct {
	db          *sql.DB
	http        *http.Client
	forecastURL string
	searchURL   string

	// Mehrere Tabs zur selben Zeit sollen nur einen Abruf auslösen.
	mu     sync.Mutex
	failed map[string]time.Time // letzter Fehlschlag je Ort
}

func newClient(db *sql.DB) *client {
	return &client{
		db:          db,
		http:        &http.Client{Timeout: 8 * time.Second},
		forecastURL: "https://api.open-meteo.com/v1/forecast",
		searchURL:   "https://geocoding-api.open-meteo.com/v1/search",
		failed:      map[string]time.Time{},
	}
}

func (c *client) get(ctx context.Context, base string, query url.Values, into any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"?"+query.Encode(), nil)
	if err != nil {
		return err
	}
	res, err := c.http.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return fmt.Errorf("Open-Meteo antwortet mit %s", res.Status)
	}
	return json.NewDecoder(io.LimitReader(res.Body, 1<<20)).Decode(into)
}

// search findet Orte nach Namen. Postleitzahlen kennt der Dienst nur lückenhaft.
func (c *client) search(ctx context.Context, name string) ([]place, error) {
	var answer struct {
		Results []struct {
			place
			Admin1  string `json:"admin1"`
			Admin3  string `json:"admin3"`
			Country string `json:"country"`
		} `json:"results"`
	}
	err := c.get(ctx, c.searchURL, url.Values{"name": {name}, "count": {"8"}, "language": {"de"}}, &answer)
	if err != nil {
		return nil, err
	}
	var places []place
	for _, r := range answer.Results {
		p := r.place
		for _, part := range []string{r.Admin3, r.Admin1, r.Country} {
			if part == "" || part == p.Name {
				continue
			}
			if p.Region != "" {
				p.Region += ", "
			}
			p.Region += part
		}
		places = append(places, p)
	}
	return places, nil
}

// roundCoordinate rundet auf etwa einen Kilometer. Genauer braucht es das
// Wetter nicht, und der Dienst erfährt den Standort nur ungefähr.
func roundCoordinate(f float64) float64 { return math.Round(f*100) / 100 }

// forecast liefert die Vorhersage und wann sie abgerufen wurde. Fällt der
// Dienst aus, kommt die letzte bekannte, solange sie noch taugt.
func (c *client) forecast(ctx context.Context, p place) (forecast, time.Time, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	format := func(f float64) string { return strconv.FormatFloat(roundCoordinate(f), 'f', 2, 64) }
	lat, lon := format(p.Latitude), format(p.Longitude)
	key := "weather:" + lat + "," + lon

	cached, fetched, err := c.load(ctx, key)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return forecast{}, time.Time{}, err
	}
	known := err == nil
	now := time.Now()
	if known && now.Sub(fetched) < freshFor {
		return cached, fetched, nil
	}

	err = errors.New("Open-Meteo war gerade nicht erreichbar")
	if now.Sub(c.failed[key]) >= retryAfter {
		var f forecast
		// Der Abruf nützt auch anderen Tabs, daher läuft er zu Ende, wenn
		// dieser geschlossen wird.
		err = c.get(context.WithoutCancel(ctx), c.forecastURL, url.Values{
			"latitude":  {lat},
			"longitude": {lon},
			"current":   {"temperature_2m,apparent_temperature,weather_code,is_day"},
			"daily":     {"weather_code,temperature_2m_max,temperature_2m_min,precipitation_probability_max,sunrise,sunset"},
			"timezone":  {"auto"},
			// Einer mehr als angezeigt, falls inzwischen ein neuer Tag beginnt
			"forecast_days": {strconv.Itoa(shownDays + 1)},
		}, &f)
		if err == nil && !f.valid() {
			err = errors.New("Open-Meteo: unvollständige Antwort")
		}
		if err == nil {
			delete(c.failed, key)
			return f, now, c.save(context.WithoutCancel(ctx), key, f, now)
		}
		slog.Warn("Wetter nicht abrufbar", "err", err)
		c.failed[key] = now
	}
	if known && now.Sub(fetched) < usableFor {
		return cached, fetched, nil
	}
	return forecast{}, time.Time{}, errUnavailable
}

// errUnavailable: weder der Dienst noch der Zwischenspeicher hilft weiter.
var errUnavailable = errors.New("keine Wetterdaten")

func (c *client) load(ctx context.Context, key string) (forecast, time.Time, error) {
	var value string
	var expires int64
	err := c.db.QueryRowContext(ctx, "SELECT value, expires_at FROM cache WHERE key = ?", key).Scan(&value, &expires)
	if err != nil {
		return forecast{}, time.Time{}, err
	}
	var f forecast
	if json.Unmarshal([]byte(value), &f) != nil || !f.valid() {
		return forecast{}, time.Time{}, sql.ErrNoRows // wie nicht vorhanden
	}
	return f, time.Unix(expires, 0).Add(-freshFor), nil
}

func (c *client) save(ctx context.Context, key string, f forecast, now time.Time) error {
	value, err := json.Marshal(f)
	if err != nil {
		return err
	}
	if _, err := c.db.ExecContext(ctx, `INSERT INTO cache (key, value, expires_at) VALUES (?, ?, ?)
		ON CONFLICT (key) DO UPDATE SET value = excluded.value, expires_at = excluded.expires_at`,
		key, string(value), now.Add(freshFor).Unix()); err != nil {
		return err
	}
	// Frühere Orte nicht ewig aufheben
	_, err = c.db.ExecContext(ctx, "DELETE FROM cache WHERE key LIKE 'weather:%' AND expires_at < ?", now.Add(-usableFor).Unix())
	return err
}
