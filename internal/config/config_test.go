package config

import (
	"os"
	"path/filepath"
	"testing"
)

func write(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.toml")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestLoad(t *testing.T) {
	tests := map[string]struct {
		path string
		want string
	}{
		"ohne Datei":     {"", ":8080"},
		"leere Datei":    {write(t, ""), ":8080"},
		"eigene Adresse": {write(t, `listen = "127.0.0.1:9000"`), "127.0.0.1:9000"},
		"Beispieldatei":  {"../../deploy/config.example.toml", ":8080"},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			cfg, err := Load(tt.path)
			if err != nil {
				t.Fatal(err)
			}
			if cfg.Listen != tt.want {
				t.Errorf("Listen = %q, erwartet %q", cfg.Listen, tt.want)
			}
		})
	}
}

func TestLogoutStandard(t *testing.T) {
	cfg, err := Load(write(t, "[oidc]\nenabled = true\n"))
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.OIDC.Logout {
		t.Error("logout soll standardmäßig an sein – sonst wirkt Abmelden nicht")
	}
	cfg, err = Load(write(t, "[oidc]\nenabled = true\nlogout = false\n"))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.OIDC.Logout {
		t.Error("logout = false muss durchkommen")
	}
}

func TestLoadErrors(t *testing.T) {
	for name, path := range map[string]string{
		"Datei fehlt":           filepath.Join(t.TempDir(), "fehlt.toml"),
		"unbekannter Schlüssel": write(t, `lisen = ":8080"`),
		"oidc only ohne oidc":   write(t, "[oidc]\nonly = true\n"),
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := Load(path); err == nil {
				t.Error("Fehler erwartet")
			}
		})
	}
}
