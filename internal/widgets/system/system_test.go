package system

import (
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"homecloud/internal/dashboard"
)

// Werte wie auf einem Pi 5 mit 8 GB
func fakePi(t *testing.T) string {
	root := t.TempDir()
	write(t, root, "proc/stat", "cpu  100 0 100 700 100 0 0 0 50 0\ncpu0 1 2 3\n")
	write(t, root, "proc/meminfo", "MemTotal:        8388608 kB\nMemFree:  1 kB\nMemAvailable:    6291456 kB\n")
	write(t, root, "sys/class/hwmon/hwmon0/name", "rp1_adc\n")
	write(t, root, "sys/class/hwmon/hwmon0/temp1_input", "99000\n")
	write(t, root, "sys/class/hwmon/hwmon1/name", "cpu_thermal\n")
	write(t, root, "sys/class/hwmon/hwmon1/temp1_input", "52300\n")
	return root
}

func write(t *testing.T, root, name, content string) {
	t.Helper()
	path := filepath.Join(root, name)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestRead(t *testing.T) {
	root := fakePi(t)
	r := &reader{root: root, dataPath: root}
	if _, err := r.read(); err != nil {
		t.Fatal(err)
	}
	// 100 Einheiten später: 20 user, 5 system, 65 idle, 10 iowait
	write(t, root, "proc/stat", "cpu  120 0 105 765 110 0 0 0 60 0\n")
	s, err := r.read()
	if err != nil {
		t.Fatal(err)
	}
	if math.Abs(s.CPU-25) > 0.01 {
		t.Errorf("CPU = %v, erwartet 25", s.CPU)
	}
	if !s.HasTemp || s.Temp != 52.3 {
		t.Errorf("Temperatur = %v, %v", s.Temp, s.HasTemp)
	}
	if s.RAM.Percent() != 25 || s.RAM.Total != 8<<30 {
		t.Errorf("RAM = %+v", s.RAM)
	}
	if len(s.Disks) != 1 || s.Disks[0].Name != "Speicher" || s.Disks[0].Total == 0 {
		t.Errorf("Platten = %+v", s.Disks)
	}
}

func TestReadWithoutHwmon(t *testing.T) {
	root := fakePi(t)
	if err := os.RemoveAll(filepath.Join(root, "sys/class/hwmon")); err != nil {
		t.Fatal(err)
	}
	r := &reader{root: root, dataPath: root}
	if _, ok := r.temp(); ok {
		t.Error("Temperatur ohne Sensor")
	}
	write(t, root, "sys/class/thermal/thermal_zone0/temp", "61000\n")
	if temp, ok := r.temp(); !ok || temp != 61 {
		t.Errorf("Temperatur = %v, %v", temp, ok)
	}
}

func TestReadError(t *testing.T) {
	root := fakePi(t)
	write(t, root, "proc/stat", "kaputt\n")
	if _, err := (&reader{root: root, dataPath: root}).read(); err == nil {
		t.Error("kein Fehler bei unlesbarer proc/stat")
	}
}

func TestRender(t *testing.T) {
	w, err := New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	render := func() string {
		t.Helper()
		html, err := w.Render(t.Context(), dashboard.Instance{ID: 7})
		if err != nil {
			t.Fatal(err)
		}
		return string(html)
	}
	if body := render(); !strings.Contains(body, "keine aktuellen Werte") || !strings.Contains(body, `hx-get="/w/7"`) {
		t.Errorf("ohne Messung:\n%s", body)
	}

	now := time.Now()
	w.add(sample{At: now.Add(-window - time.Minute), CPU: 100})
	w.add(sample{At: now.Add(-window / 2), CPU: 50})
	w.add(sample{At: now, CPU: 0, Temp: 81, HasTemp: true, RAM: usage{2 << 30, 8 << 30},
		Disks: []disk{{"System", usage{12e9, 64e9}}, {"Daten", usage{15e11, 2e12}}}})
	body := render()
	for _, want := range []string{
		`points="50.0,12.0 100.0,23.0"`, // die älteste Messung ist herausgefallen
		"höchstens 50 %", "81&nbsp;°C", "sehr heiß",
		"2,0 von 8,0 GB", "12,0 von 64,0 GB", "1,5 von 2,0 TB",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("%q fehlt in:\n%s", want, body)
		}
	}
}

func TestStaleValues(t *testing.T) {
	now := time.Now()
	if newView([]sample{{At: now.Add(-stale - time.Second)}}, now).Fresh {
		t.Error("alte Werte gelten als aktuell")
	}
}
