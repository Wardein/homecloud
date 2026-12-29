package store

import (
	"fmt"
	"io/fs"
	"path/filepath"
	"strings"
	"testing"
)

func TestOpen(t *testing.T) {
	// Sonderzeichen im Pfad dürfen die Datenquellen-URL nicht stören.
	path := filepath.Join(t.TempDir(), "meine daten?#%20.db")

	db, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("INSERT INTO users (name, password_hash) VALUES ('max', 'x')"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("INSERT INTO sessions VALUES ('t', 999, 0)"); err == nil {
		t.Error("Fremdschlüssel werden nicht geprüft")
	}
	db.Close()

	// Erneutes Öffnen behält die Daten und wiederholt keine Migration.
	if matches, _ := filepath.Glob(filepath.Join(filepath.Dir(path), "*.db")); len(matches) != 1 || matches[0] != path {
		t.Fatalf("Dateien = %q, erwartet nur %q", matches, path)
	}
	db, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	var n int
	if err := db.QueryRow("SELECT count(*) FROM users").Scan(&n); err != nil || n != 1 {
		t.Errorf("Benutzer = %d (%v), erwartet 1", n, err)
	}

	if _, err := db.Exec("PRAGMA user_version = 9999"); err != nil {
		t.Fatal(err)
	}
	db.Close()
	if db, err := Open(path); err == nil {
		db.Close()
		t.Error("neuere Schema-Version wurde akzeptiert")
	}
}

// user_version zählt die Dateien. Eine doppelte oder fehlende Nummer, etwa nach
// dem Zusammenführen zweier Branches, brächte vorhandene Datenbanken durcheinander.
func TestMigrationNumbers(t *testing.T) {
	files, err := fs.Glob(migrations, "migrations/*.sql")
	if err != nil {
		t.Fatal(err)
	}
	for i, file := range files {
		if want := fmt.Sprintf("migrations/%04d_", i+1); !strings.HasPrefix(file, want) {
			t.Errorf("%s: erwartet wird die Nummer %04d", file, i+1)
		}
	}
}
