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
	OIDC     OIDC   `toml:"oidc"`
}

// OIDC schaltet die zusätzliche Anmeldung über einen externen Anbieter ein
// (OpenID Connect, z. B. Keycloak). Die Anmeldung mit Name und Passwort
// funktioniert daneben unverändert weiter.
type OIDC struct {
	// Enabled zeigt auf der Login-Seite den Knopf zum externen Anbieter.
	Enabled bool `toml:"enabled"`
	// Issuer ist die Adresse des Anbieters,
	// z. B. "https://auth.example.org/realms/master".
	Issuer string `toml:"issuer"`
	// ClientID und ClientSecret sind die Werte des Dienstes beim Anbieter.
	// Ohne Secret muss der Client als öffentlich (PKCE) eingetragen sein.
	ClientID     string `toml:"client_id"`
	ClientSecret string `toml:"client_secret"`
	// RedirectURL ist die genaue Adresse, von der der Anbieter die Browser
	// zurückholt, z. B. "http://192.168.1.10:8080/oidc/callback".
	RedirectURL string `toml:"redirect_url"`
	// AllowedUsers beschränkt die Anmeldung auf diese Anamen (ohne Groß- und
	// Kleinschreibung). Leer heißt: jeder Benutzer des Anbieters darf sich
	// anmelden.
	AllowedUsers []string `toml:"allowed_users"`
	// Only blendet das Formular mit Name und Passwort auf der Login-Seite
	// aus; angemeldet wird dann nur über den Anbieter. Über …/login?password
	// bleibt das Formular als Ausweg erreichbar, falls der Anbieter ausfällt.
	// Braucht Enabled.
	Only bool `toml:"only"`
	// Logout beendet beim Abmelden auch die Sitzung beim Anbieter. Bleibt
	// das aus, meldet der Anbieter im Browser sofort wieder an – viele
	// halten das für einen Defekt. An ist die Empfehlung.
	Logout bool `toml:"logout"`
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
		OIDC:  OIDC{Logout: true},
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
	if cfg.OIDC.Only && !cfg.OIDC.Enabled {
		return Config{}, fmt.Errorf("Konfiguration %s: oidc only ohne oidc enabled sperrt jeden Zugang aus", path)
	}
	return cfg, nil
}
