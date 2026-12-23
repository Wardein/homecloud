// Package config lädt die Einstellungen aus einer TOML-Datei.
package config

import (
	"fmt"

	"github.com/BurntSushi/toml"
)

type Config struct {
	// Listen ist die Adresse, auf der der HTTP-Server lauscht, z. B. ":8080".
	Listen string `toml:"listen"`
	// Database ist der Pfad der SQLite-Datei.
	Database string `toml:"database"`
	// Timezone ist die Zeitzone, in der Termine gelten, z. B. "Europe/Berlin".
	Timezone string `toml:"timezone"`
	Files    Files  `toml:"files"`
}

// Files beschreibt den Ordner, den das Dateien-Widget zeigt.
type Files struct {
	// Path ist der Ordner, z. B. "/mnt/usb-share". Leer schaltet das Widget ab.
	Path string `toml:"path"`
	// Writable erlaubt Hochladen, Umbenennen, Verschieben und Löschen.
	Writable bool `toml:"writable"`
	// RequireMount verlangt, dass der Ordner auf einer eigenen Platte liegt.
	// Fehlt sie, ist der Bereich gesperrt, statt die Systemplatte zu füllen.
	RequireMount bool `toml:"require_mount"`
	// Protected sind Ordner, in denen Homecloud vor Änderungen extra nachfragt.
	Protected []string `toml:"protected"`
	// MaxUploadGB begrenzt die Größe einer Datei; 0 heißt unbegrenzt.
	MaxUploadGB int64 `toml:"max_upload_gb"`
}

// Load liest die Datei unter path. Fehlende Werte behalten ihren Standard;
// bei leerem path gelten nur die Standardwerte.
func Load(path string) (Config, error) {
	cfg := Config{
		Listen: ":8080", Database: "homecloud.db", Timezone: "Europe/Berlin",
		Files: Files{Writable: true, RequireMount: true},
	}
	if path == "" {
		return cfg, nil
	}
	meta, err := toml.DecodeFile(path, &cfg)
	if err != nil {
		return Config{}, fmt.Errorf("Konfiguration %s: %w", path, err)
	}
	// Tippfehler in Schlüsseln sollen auffallen statt still ignoriert zu werden.
	if unknown := meta.Undecoded(); len(unknown) > 0 {
		return Config{}, fmt.Errorf("Konfiguration %s: unbekannte Schlüssel %v", path, unknown)
	}
	return cfg, nil
}
