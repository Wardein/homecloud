# Homecloud-Dashboard auf dem Raspberry Pi – Projektplan

Dec 19, 2026 · @Simon

## Ziel und Umfang

Gebaut wird eine einzige Startseite für den Raspberry Pi, auf der Notizen, Kalender, Wetter, Links und der Fileserver als frei anordenbare Widgets erscheinen. Sie läuft als ein schlankes Go-Programm mit serverseitig erzeugtem HTML und wenig JavaScript.

**Im ersten Release (MVP):**

- Login, damit nicht jeder im WLAN Notizen und Dateien sieht
- Widget-Dashboard: Widgets hinzufügen, entfernen, verschieben, in der Größe ändern
- Notizen (Markdown), Kalender mit Abgleich per CalDAV, Wetteranzeige, Link-Kacheln (z. B. Jellyfin, Cockpit)
- Dateibrowser auf die Samba-Freigabe: ansehen, herunterladen, hochladen, Ordner anlegen

**Bewusst später:**

- Optik und Themes (Grundlayout reicht zunächst)
- Weitere Benutzer (das Datenmodell ist schon darauf ausgelegt)
- Zugriff von unterwegs per VPN
- Weitere Widgets (Systemstatus, Jellyfin-Neuheiten, Aufgabenliste)

## Ausgangslage auf dem Pi

Das Dashboard setzt auf dem auf, was dein `install-pi`-Skript schon einrichtet. Es ersetzt nichts davon, sondern bündelt den Zugang.

| Dienst | Wie installiert | Adresse | Rolle fürs Dashboard |
| --- | --- | --- | --- |
| Samba | apt, Freigabe `/srv/samba/freigabe` | `\\<pi>\Freigabe` | Dateien liest das Dashboard direkt aus diesem Ordner |
| Jellyfin | Docker, `network_mode: host` | `http://<pi>:8096` | Link-Kachel, später Status |
| Cockpit | apt | `https://<pi>:9090` | Link-Kachel |
| Docker | apt | – | wird fürs Dashboard nicht benötigt |

Zwei Punkte aus dem Skript wirken sich auf das Projekt aus:

- Die Freigabe ist mit `guest ok = yes` und `chmod 777` offen. Das Dashboard sollte trotzdem einen Login haben, weil es Uploads erlaubt.
- Laut README stirbt die SD-Karte bald. Datenbank und Uploads gehören deshalb auf die externe Festplatte, nicht auf die SD-Karte.

## Architektur

Das ganze Dashboard ist ein einziges Go-Programm. Es erzeugt das HTML auf dem Server und schickt dem Browser nur fertige Seitenteile.

- **Go 1.24+** mit `net/http` und `html/template` aus der Standardbibliothek
- **HTMX** im Browser für das Nachladen und Speichern einzelner Widgets ohne Seiten-Reload
- **SQLite** für alles, was gespeichert werden muss
- **Ein Binary**: Templates, CSS, JavaScript und Datenbank-Migrationen sind eingebaut

```text
                    ┌─ homecloud (ein Go-Binary) ──────────┐
┌──────────────┐    │ ┌──────────────────────────────────┐ │    ┌──────────────────────────┐
│ Browser      │HTTP│ │ HTTP-Server                      │ │ ┌─▶│ SQLite-Datei             │
│ HTML + HTMX  │───▶│ │ net/http, Login, CSRF            │ │ │  │ externe Platte           │
│ gridstack.js │    │ └────────────────┬─────────────────┘ │ │  └──────────────────────────┘
└──────────────┘    │ ┌────────────────▼─────────────────┐ │ │  ┌──────────────────────────┐
                    │ │ Widgets                          │─┼─┼─▶│ Samba-Freigabe           │
                    │ │ Notizen · Kalender · Wetter      │ │ │  │ /srv/samba/freigabe      │
                    │ │ Links · Dateien                  │ │ │  └──────────────────────────┘
                    │ └──────────────────────────────────┘ │ │  ┌──────────────────────────┐
                    │ ┌──────────────────────────────────┐ │ ├─▶│ Open-Meteo (Wetter)      │
                    │ │ Eingebettet (go:embed)           │ │ │  └──────────────────────────┘
                    │ │ Templates, htmx.js, CSS, SQL     │ │ │  ┌──────────────────────────┐
                    │ └──────────────────────────────────┘ │ └─▶│ Jellyfin, Cockpit        │
                    └──────────────────────────────────────┘    └──────────────────────────┘
```

Der Browser spricht nur mit dem Go-Programm. Datenbank, Freigabe, Wetterdienst und Link-Ziele erreicht ausschließlich der Server.

## Widget-System

Jedes Widget ist ein Go-Typ, der ein gemeinsames Interface erfüllt und sich beim Start in einer Registry anmeldet. Ein neues Widget bedeutet also: eine Datei mit Go-Code, ein Template, eine Zeile Registrierung.

```go
type Widget interface {
    Type() string                       // "notes", "weather", ...
    Title() string                      // Anzeigename im "Widget hinzufügen"-Menü
    DefaultConfig() json.RawMessage     // z. B. Ort fürs Wetter
    DefaultSize() (w, h int)            // Rasterzellen
    Render(ctx context.Context, inst Instance) (template.HTML, error)
    Routes(mux *http.ServeMux)          // eigene Aktionen, z. B. Notiz speichern
}
```

**So entsteht die Seite:**

1. Der Server liefert das Dashboard-Gerüst mit einem leeren Platzhalter pro Widget-Instanz.
2. Jeder Platzhalter lädt seinen Inhalt per HTMX von `/w/{id}` nach. Ein langsames Widget (Wetter) blockiert so nicht die Seite.
3. Widgets mit wechselnden Daten erneuern sich selbst, z. B. `hx-trigger="load, every 15m"`.

**Anpassen der Seite:**

- Ein Schalter „Bearbeiten“ blendet Griffe zum Verschieben und Größeändern ein.
- Das Raster ist ein CSS-Grid mit 12 Spalten. Position und Größe jeder Instanz stehen in der Datenbank (`x`, `y`, `w`, `h`).
- Nach dem Verschieben schickt der Browser das neue Layout als JSON an `PUT /api/layout`.
- Drag & Resize übernimmt gridstack.js. Es wird nur im Bearbeiten-Modus geladen, sein Layout-Format entspricht direkt x, y, w, h.
- Jede Instanz hat ein Zahnrad für ihre Einstellungen (z. B. Wetterort, welcher Ordner im Dateibrowser).

Dasselbe Widget darf mehrfach vorkommen, etwa zwei Notiz-Widgets oder zwei Link-Gruppen.

## Die Widgets

Fünf Widgets bilden das MVP. Alle Daten außer dem Wetter bleiben auf dem Pi.

| Widget | Was es zeigt / kann | Datenquelle | Technik |
| --- | --- | --- | --- |
| Notizen | Liste von Notizen, Bearbeiten im Widget, Markdown-Vorschau, Anheften | SQLite | Speichern per HTMX, Markdown-Rendering serverseitig (goldmark) |
| Kalender | Monats- oder Wochenansicht, Einträge anlegen, nächste Termine; Abgleich mit Handy und PC | SQLite | Einträge im iCalendar-Format, CalDAV-Server im Programm |
| Wetter | Aktuell, heute, nächste Tage für einen Ort | Open-Meteo (kein API-Key nötig) | Abruf durch den Server, Zwischenspeicher für 30 Minuten |
| Links | Kacheln mit Name, Symbol, URL; optional grün/rot, ob der Dienst erreichbar ist | SQLite | Erreichbarkeit per HTTP-Anfrage aus dem Server, z. B. an Jellyfin |
| Dateien | Ordner der Freigabe durchsuchen, Download, Upload, neuer Ordner | Dateisystem des Pi | Siehe Abschnitt „Dateizugriff“ |

Der Wetterabruf läuft absichtlich über den Server: Der Browser fragt nur den Pi, und viele offene Tabs erzeugen trotzdem nur einen Abruf pro halbe Stunde.

**Kalender-Abgleich:** Das Programm ist selbst ein CalDAV-Server, dem Standardprotokoll für Kalender. Termine werden als iCalendar (`.ics`, RFC 5545) gespeichert, dem Format, das alle gängigen Kalender-Apps verstehen.

- iPhone und macOS: CalDAV-Konto direkt in den Systemeinstellungen
- Android: über die App DAVx⁵
- PC: Thunderbird oder jede andere CalDAV-fähige App
- Bausteine in Go: `github.com/emersion/go-webdav` (CalDAV-Server) und `github.com/emersion/go-ical` (iCalendar lesen und schreiben)
- Zusätzlich ein Export-Link als `.ics`-Datei, z. B. zum Abonnieren in anderen Kalendern

## Dateizugriff auf den Fileserver

Das Dashboard läuft auf demselben Pi wie Samba und liest den Ordner `/srv/samba/freigabe` deshalb direkt über das Dateisystem. Das SMB-Protokoll braucht es dafür nicht, was schneller und einfacher ist.

- **Kein Ausbruch aus dem Ordner:** Alle Zugriffe laufen über `os.Root` (seit Go 1.24). Pfade wie `../../etc/passwd` oder Symlinks nach außen werden damit vom Betriebssystem abgewiesen.
- **Download:** `http.ServeContent` liefert Dateien mit Range-Unterstützung aus. Große Dateien und Videos lassen sich so fortsetzen und spulen.
- **Upload:** Der Server schreibt den Datenstrom direkt auf die Platte, statt ihn im RAM zu sammeln. Erst in eine temporäre Datei, nach Erfolg umbenennen. Eine maximale Größe ist einstellbar.
- **Rechte:** Der Dienst läuft als eigener Benutzer, der zur Gruppe der Freigabe gehört. Hochgeladene Dateien sind dann auch per Samba sicht- und änderbar.
- **Vorschau:** Bilder und Textdateien direkt im Browser, alles andere als Download. Thumbnails kommen später.
- **Löschen und Umbenennen:** erst nach dem MVP, mit Rückfrage im Browser.

## Datenmodell

Eine SQLite-Datei auf der externen Platte reicht, zum Beispiel `/srv/homecloud/homecloud.db`. Der Treiber `modernc.org/sqlite` ist reines Go: kein C-Compiler nötig, das Cross-Kompilieren für den Pi bleibt einfach.

| Tabelle | Wichtige Spalten | Zweck |
| --- | --- | --- |
| `users` | id, name, password\_hash | Login (bcrypt) |
| `sessions` | token, user\_id, expires\_at | Angemeldete Browser |
| `widget_instances` | id, user\_id, type, x, y, w, h, config (JSON) | Layout und Einstellungen jedes Widgets |
| `notes` | id, user\_id, title, body, pinned, updated\_at | Notizen |
| `events` | id, user\_id, uid, etag, start, end, ical (Originaltext des Termins), updated\_at | Kalendereinträge; start/end nur für schnelle Abfragen, maßgeblich ist der iCalendar-Text |
| `links` | id, instance\_id, name, url, icon, check\_status, sort | Link-Kacheln |
| `cache` | key, value, expires\_at | z. B. Wetterantwort |

Migrationen sind nummerierte SQL-Dateien, die per `embed` im Programm stecken und beim Start automatisch angewendet werden. Ein Backup ist dann nur das Kopieren dieser einen Datei.

## Projektstruktur

Ein neues Repo mit Standard-Go-Layout. Jedes Widget bekommt sein eigenes Paket, damit es unabhängig wächst.

```text
homecloud/
├── cmd/homecloud/main.go        # Start: Config laden, DB öffnen, Server starten
├── internal/
│   ├── server/                  # Routen, Middleware (Login, CSRF, Logging)
│   ├── auth/                    # Benutzer, Passwörter, Sessions
│   ├── store/                   # SQLite-Zugriff + migrations/*.sql
│   ├── dashboard/               # Layout laden/speichern, Widget-Registry
│   ├── files/                   # Dateibrowser auf os.Root
│   └── widgets/
│       ├── notes/
│       ├── calendar/
│       ├── weather/
│       └── links/
├── web/
│   ├── templates/               # html/template, ein Template pro Widget
│   └── static/                  # htmx.min.js, app.css, layout.js
├── deploy/
│   ├── homecloud.service        # systemd-Unit
│   └── config.example.toml
├── Makefile                     # build, build-pi, deploy, test
└── README.md
```

Templates und statische Dateien werden mit `//go:embed` ins Programm eingebaut. Auf den Pi kommt am Ende nur eine Datei plus Konfiguration.

## Sicherheit und Login

Das Dashboard bleibt zunächst im Heimnetz und bekommt trotzdem einen richtigen Login, weil es Dateien schreiben kann.

- Passwörter als bcrypt-Hash; der erste Benutzer wird per Befehl angelegt (`homecloud useradd max`).
- Session-Cookie mit `HttpOnly`, `SameSite=Lax`, Ablauf nach z. B. 30 Tagen.
- CSRF-Token für alle ändernden Anfragen; HTMX schickt es automatisch als Header mit.
- Bremse gegen Passwort-Raten: kurze Wartezeit nach mehreren Fehlversuchen.
- HTML wird ausschließlich über `html/template` erzeugt, das Eingaben automatisch maskiert. Markdown aus Notizen wird vor der Anzeige bereinigt.
- **Zugriff von unterwegs:** nicht per Portfreigabe im Router, sondern später über ein VPN wie WireGuard oder Tailscale. HTTPS kann dann ein vorgeschalteter Caddy übernehmen. Kalender-Apps melden sich bei CalDAV mit Benutzername und Passwort an: Dafür gibt es pro Gerät ein eigenes App-Passwort, das sich einzeln widerrufen lässt.

## Effizienz und Deployment

Ziel ist ein Dienst, den man auf dem Pi kaum bemerkt: Zielwert unter 50 MB RAM im Leerlauf und nahezu keine CPU-Last, solange niemand die Seite nutzt.

**Was das schlank hält:**

- Nur Go-Standardbibliothek für HTTP und Templates (`net/http` mit Routing seit Go 1.22). Wenige externe Pakete: SQLite-Treiber, Markdown, bcrypt.
- Kein Frontend-Framework und kein Build-Schritt fürs JavaScript. HTMX plus ein kleines Layout-Skript.
- Widgets laden einzeln und nur, wenn sie sichtbar sind; Wetter und Link-Status sind zwischengespeichert.
- Statische Dateien mit langem Cache-Header und gzip.
- Keine Hintergrundjobs, die ohne Anfrage laufen.

**Bauen und Ausrollen:**

```bash
# auf deinem Rechner
CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -ldflags="-s -w" -o homecloud ./cmd/homecloud
scp homecloud pi:/usr/local/bin/
ssh pi sudo systemctl restart homecloud
```

Auf dem Pi läuft das Programm als systemd-Dienst mit eigenem Benutzer und eingeschränkten Rechten (`ProtectSystem=strict`, Schreibzugriff nur auf Datenordner und Freigabe). Docker ist für das Dashboard nicht nötig. Die Installation kann später als Schritt in dein `install-pi`-Skript wandern.

`GOARCH=arm64` passt zu deinem Raspberry Pi 5 mit 64-Bit-Raspberry-Pi-OS Lite.

## Meilensteine

Jeder Schritt endet mit etwas, das auf dem Pi läuft. So siehst du früh Ergebnisse und merkst Probleme mit der Hardware rechtzeitig.

- [ ] **M0 Grundgerüst:** Privates Repo homecloud, Go-Modul, Server mit einer „Hallo“-Seite, eingebettete Templates, Makefile, systemd-Dienst. Ergebnis: Seite ist unter `http://<pi>:8080` erreichbar.
- [x] **M1 Login und Datenbank:** SQLite mit Migrationen, Benutzer anlegen, Login/Logout, CSRF.
- [x] **M2 Widget-Gerüst + Links:** Interface, Registry, Dashboard mit festem Raster, Link-Widget inkl. Jellyfin und Cockpit.
- [x] **M3 Notizen:** anlegen, bearbeiten, Markdown, anheften.
- [x] **M4 Wetter:** Open-Meteo-Abruf, Zwischenspeicher, Ort einstellbar.
- [x] **M5 Kalender:** Monatsansicht, Einträge anlegen und bearbeiten, „Nächste Termine“, CalDAV-Abgleich mit Handy und PC, .ics-Export.
- [x] **M6 Dateien:** Ordner durchsuchen, Download, Upload, neuer Ordner.
- [x] **M7 Layout-Editor:** Widgets hinzufügen/entfernen, verschieben, Größe ändern, speichern.
- [ ] **M8 Feinschliff:** Optik, Dark Mode, Backup-Befehl, VPN-Zugang, Aufnahme ins `install-pi`-Skript.

M3 bis M6 hängen nur von M2 ab und können in beliebiger Reihenfolge kommen.

## Entscheidungen

Alle Punkte sind entschieden.

| Frage | Optionen | Stand |
| --- | --- | --- |
| Welches Pi-Modell und welches OS? | Pi 3/4/5, 32 oder 64 Bit | Raspberry Pi 5 mit 64-Bit-Raspberry-Pi-OS Lite |
| Wie viele Benutzer? | nur du / Familie mit eigenen Notizen und Layouts | Erst nur du; Datenmodell von Anfang an mehrbenutzerfähig |
| Drag & Resize | gridstack.js / eigenes Skript | gridstack.js, nur im Bearbeiten-Modus geladen |
| Kalender mit dem Handy abgleichen? | nein / ICS-Import / CalDAV-Server | Ja: iCalendar-Format, Abgleich per CalDAV |
| Zugriff von unterwegs? | nur Heimnetz / VPN | Erst Heimnetz, später per VPN |
| Repo-Name und Sichtbarkeit | z. B. `homecloud`, privat oder öffentlich | Neues privates Repo homecloud |
| Port | 80 / 8080 | 8080 |
