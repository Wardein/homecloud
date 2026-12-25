// Package system zeigt Temperatur, CPU, RAM und Speicherplatz des Rechners.
package system

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"html/template"
	"log/slog"
	"math"
	"net/http"
	"strings"
	"sync"
	"time"

	"homecloud/internal/dashboard"
	"homecloud/web"
)

const (
	interval = 5 * time.Second  // Das Template fragt im selben Takt nach.
	window   = 10 * time.Minute // Länge des Verlaufs
	stale    = 30 * time.Second // Ältere Werte gelten nicht mehr als aktuell.
)

type Widget struct {
	templates *template.Template
	reader    *reader // nur für Run

	mu      sync.Mutex
	history []sample // höchstens window alt, die neueste zuletzt
}

// New misst den Speicherplatz auf der Systemplatte und dort, wo dataPath liegt.
func New(dataPath string) (*Widget, error) {
	templates, err := web.Templates("widgets/system.html")
	if err != nil {
		return nil, err
	}
	return &Widget{templates: templates, reader: &reader{root: "/", dataPath: dataPath}}, nil
}

func (*Widget) Type() string                   { return "system" }
func (*Widget) Title() string                  { return "System" }
func (*Widget) Icon() string                   { return "🖥️" }
func (*Widget) Description() string            { return "Temperatur, CPU und Speicher" }
func (*Widget) DefaultConfig() json.RawMessage { return json.RawMessage("{}") }
func (*Widget) DefaultSize() (w, h int)        { return 6, 3 }
func (*Widget) Routes(*http.ServeMux)          {}

// Run misst regelmäßig, bis ctx endet. So hat der Verlauf keine Lücken, auch
// wenn niemand die Seite offen hat; er liegt nur im RAM.
func (s *Widget) Run(ctx context.Context) {
	_, _ = s.reader.cpu() // Ausgangswert
	failed := false
	// Die erste Messung kommt schnell, damit das Widget nicht lange leer bleibt.
	for wait := time.Second; ; wait = interval {
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
		now, err := s.reader.read()
		if err != nil {
			if !failed {
				slog.Error("Systemwerte nicht lesbar", "err", err)
			}
			failed = true
			continue
		}
		failed = false
		s.add(now)
	}
}

func (s *Widget) add(now sample) {
	s.mu.Lock()
	defer s.mu.Unlock()
	old := 0
	for old < len(s.history) && now.At.Sub(s.history[old].At) > window {
		old++
	}
	s.history = append(s.history[old:], now)
}

type meter struct {
	Name    string
	Percent int
	Detail  string
}

type view struct {
	InstanceID int64
	Fresh      bool // aktuelle Werte vorhanden

	HasTemp bool
	Temp    int
	State   string // "", "warm" oder "hot"
	Level   int    // Höhe der Säule im Thermometer
	Top     int    // oberes Ende der Säule

	CPU    int
	Peak   int    // höchste Auslastung im Verlauf
	Points string // Linie des Verlaufs, 100 breit und 24 hoch

	Meters []meter
}

func (s *Widget) Render(_ context.Context, inst dashboard.Instance) (template.HTML, error) {
	s.mu.Lock()
	v := newView(s.history, time.Now())
	s.mu.Unlock()
	v.InstanceID = inst.ID
	var buf bytes.Buffer
	err := s.templates.ExecuteTemplate(&buf, "view", v)
	return template.HTML(buf.String()), err
}

func newView(history []sample, now time.Time) view {
	if len(history) == 0 || now.Sub(history[len(history)-1].At) > stale {
		return view{}
	}
	last := history[len(history)-1]
	v := view{Fresh: true, HasTemp: last.HasTemp, Temp: round(last.Temp), CPU: round(last.CPU)}

	// Der Pi 5 drosselt ab 80 °C.
	switch {
	case v.Temp >= 80:
		v.State = "hot"
	case v.Temp >= 70:
		v.State = "warm"
	}
	// Die Skala reicht von 20 bis 90 °C; das Rohr geht von y = 12 bis 76.
	v.Level = round(64 * min(1, max(0.04, (last.Temp-20)/70)))
	v.Top = 76 - v.Level

	var points strings.Builder
	for _, p := range history {
		x := 100 - 100*last.At.Sub(p.At).Seconds()/window.Seconds()
		fmt.Fprintf(&points, "%.1f,%.1f ", x, 23-22*p.CPU/100)
		v.Peak = max(v.Peak, round(p.CPU))
	}
	v.Points = strings.TrimSpace(points.String())

	// RAM zählt man in 1024er-Schritten, Platten in 1000er-Schritten.
	v.Meters = append(v.Meters, meter{"RAM", round(last.RAM.Percent()), amount(last.RAM, 1<<30, "GB")})
	for _, d := range last.Disks {
		unit, name := 1e9, "GB"
		if d.Total >= 1e12 {
			unit, name = 1e12, "TB"
		}
		v.Meters = append(v.Meters, meter{d.Name, round(d.Percent()), amount(d.usage, unit, name)})
	}
	return v
}

func round(f float64) int { return int(math.Round(f)) }

func amount(u usage, unit float64, name string) string {
	number := func(n uint64) string {
		f := float64(n) / unit
		if f >= 100 {
			return fmt.Sprintf("%.0f", f)
		}
		return strings.Replace(fmt.Sprintf("%.1f", f), ".", ",", 1)
	}
	return number(u.Used) + " von " + number(u.Total) + " " + name
}
