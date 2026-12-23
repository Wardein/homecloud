package system

import (
	"bufio"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// sample ist eine Messung.
type sample struct {
	At      time.Time
	CPU     float64 // Auslastung aller Kerne in Prozent
	Temp    float64 // Grad Celsius
	HasTemp bool
	RAM     usage
	Disks   []disk
}

// usage zählt Bytes.
type usage struct{ Used, Total uint64 }

func (u usage) Percent() float64 {
	if u.Total == 0 {
		return 0
	}
	return 100 * float64(u.Used) / float64(u.Total)
}

type disk struct {
	Name string
	usage
}

// reader liest die Werte, die der Linux-Kernel als Textdateien bereitstellt.
type reader struct {
	root     string // "/", in Tests ein eigener Ordner
	dataPath string // liegt auf der Platte mit den Daten
	busy     uint64 // Stand der letzten Messung, siehe cpu
	total    uint64
}

func (r *reader) read() (sample, error) {
	s := sample{At: time.Now()}
	var errCPU, errRAM error
	s.CPU, errCPU = r.cpu()
	s.RAM, errRAM = r.ram()
	s.Temp, s.HasTemp = r.temp()
	s.Disks = r.disks()
	return s, errors.Join(errCPU, errRAM)
}

// cpu liefert die Auslastung seit dem vorigen Aufruf. Der Kernel zählt nur die
// Zeit seit dem Start, daher braucht es zwei Stände.
func (r *reader) cpu() (float64, error) {
	content, err := os.ReadFile(filepath.Join(r.root, "proc/stat"))
	if err != nil {
		return 0, err
	}
	line, _, _ := strings.Cut(string(content), "\n")
	fields := strings.Fields(line)
	// cpu user nice system idle iowait irq softirq steal; was danach kommt,
	// steckt schon in user und nice.
	if len(fields) < 9 || fields[0] != "cpu" {
		return 0, fmt.Errorf("proc/stat: unerwartete Zeile %q", line)
	}
	var busy, total uint64
	for i, field := range fields[1:9] {
		n, err := strconv.ParseUint(field, 10, 64)
		if err != nil {
			return 0, fmt.Errorf("proc/stat: %w", err)
		}
		total += n
		if i != 3 && i != 4 {
			busy += n
		}
	}
	lastBusy, lastTotal := r.busy, r.total
	r.busy, r.total = busy, total
	// iowait kann laut Kernel-Doku auch mal kleiner werden.
	if total <= lastTotal || busy < lastBusy {
		return 0, nil
	}
	return min(100, 100*float64(busy-lastBusy)/float64(total-lastTotal)), nil
}

func (r *reader) ram() (usage, error) {
	file, err := os.Open(filepath.Join(r.root, "proc/meminfo"))
	if err != nil {
		return usage{}, err
	}
	defer file.Close()
	values := map[string]uint64{}
	for lines := bufio.NewScanner(file); lines.Scan(); {
		name, rest, _ := strings.Cut(lines.Text(), ":")
		if fields := strings.Fields(rest); len(fields) > 0 {
			values[name], _ = strconv.ParseUint(fields[0], 10, 64)
		}
	}
	// MemAvailable zählt den Zwischenspeicher mit, den Linux jederzeit freigibt.
	total, available := values["MemTotal"], values["MemAvailable"]
	if total == 0 || available > total {
		return usage{}, errors.New("proc/meminfo: Angaben fehlen")
	}
	return usage{Used: (total - available) * 1024, Total: total * 1024}, nil
}

// Namen der CPU-Sensoren: Raspberry Pi, AMD, Intel
var cpuSensors = []string{"cpu_thermal", "k10temp", "coretemp"}

func (r *reader) temp() (celsius float64, ok bool) {
	names, _ := filepath.Glob(filepath.Join(r.root, "sys/class/hwmon/*/name"))
	for _, path := range names {
		name, err := os.ReadFile(path)
		if err != nil || !slices.Contains(cpuSensors, strings.TrimSpace(string(name))) {
			continue
		}
		if t, ok := readMilli(filepath.Join(filepath.Dir(path), "temp1_input")); ok {
			return t, true
		}
	}
	return readMilli(filepath.Join(r.root, "sys/class/thermal/thermal_zone0/temp"))
}

func readMilli(path string) (float64, bool) {
	content, err := os.ReadFile(path)
	if err != nil {
		return 0, false
	}
	n, err := strconv.Atoi(strings.TrimSpace(string(content)))
	return float64(n) / 1000, err == nil
}

// disks liefert die Systemplatte und, falls es eine andere ist, die Datenplatte.
func (r *reader) disks() []disk {
	system, okSystem := diskUsage(r.root)
	data, okData := diskUsage(r.dataPath)
	switch {
	case okSystem && okData && !sameDevice(r.root, r.dataPath):
		return []disk{{"System", system}, {"Daten", data}}
	case okSystem:
		return []disk{{"Speicher", system}}
	}
	return nil
}

func diskUsage(path string) (usage, bool) {
	var fs syscall.Statfs_t
	if err := syscall.Statfs(path, &fs); err != nil || fs.Blocks == 0 {
		return usage{}, false
	}
	size := uint64(fs.Bsize)
	used := (fs.Blocks - fs.Bfree) * size
	// Wie df: Was nur root belegen darf, zählt nicht zum Platz.
	return usage{Used: used, Total: used + fs.Bavail*size}, true
}

func sameDevice(a, b string) bool {
	var sa, sb syscall.Stat_t
	return syscall.Stat(a, &sa) == nil && syscall.Stat(b, &sb) == nil && sa.Dev == sb.Dev
}
