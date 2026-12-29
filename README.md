# Homecloud

Dashboard für den Raspberry Pi: Notizen, Kalender, Wetter, Links, Dateien und
Wake on LAN auf einer Seite. Ein einziges Go-Programm mit serverseitig
erzeugtem HTML.

Ziele, Architektur und Meilensteine: [Projektplan](Homecloud-Projektplan.md).

## Entwickeln

Benötigt Go 1.26 oder neuer. Vor dem ersten Start einen Benutzer anlegen, das
Passwort wird abgefragt:

```bash
go run ./cmd/homecloud useradd max
```

| Befehl | Wirkung |
| --- | --- |
| `make run` | Server lokal starten: <http://localhost:8080> |
| `make check` | Tests, `go vet` und Formatprüfung |
| `make build` | Binary für diesen Rechner: `bin/homecloud` |
| `make build-pi` | Binary für den Pi (arm64): `bin/pi/homecloud` |
| `make deploy PI=benutzer@adresse` | Auf dem Pi installieren oder aktualisieren |

`make run` nutzt `config.dev.toml`: Das Dateien-Widget zeigt dann den Ordner
`testdateien/` im Projekt.

Lokal liegt die Datenbank in `homecloud.db` im Projektordner. Schemaänderungen
kommen als neue, fortlaufend nummerierte Datei nach `internal/store/migrations/`
und laufen beim Start automatisch; bestehende Dateien nicht mehr ändern.

Ein neues Widget besteht aus einem Paket unter `internal/widgets/`, das
`dashboard.Widget` erfüllt, einem Template unter `web/templates/widgets/` und der
Registrierung in `cmd/homecloud/main.go`. Als Vorlage dient `links`. Neue Widgets
erscheinen bei jedem Benutzer einmal automatisch auf der Seite und stehen im Menü
„Widgets“. Dort lassen sie sich aus- und wieder einblenden; Inhalt, Einstellungen
und Platz bleiben dabei erhalten. Sind mehrere Widgets einer Art sinnvoll, erfüllt
sie zusätzlich `dashboard.Repeatable`.

`web/static/htmx.min.js` ist htmx 2.0.11, `gridstack-all.js` und
`gridstack.min.css` sind gridstack 14.1.1, alles unverändert aus den npm-Paketen.

Die Schriften Outfit und Kalam (SIL Open Font License) stammen aus den npm-Paketen
`@fontsource-variable/outfit` und `@fontsource/kalam`, je Version 5.3.1.

Templates und CSS sind ins Programm eingebettet. Nach Änderungen daran den
Server neu starten.

## Anmeldung über einen Anbieter (OIDC)

Mit dem Abschnitt `[oidc]` in der Konfiguration (siehe `deploy/config.example.toml`)
zeigt die Login-Seite zusätzlich einen Knopf zur Anmeldung bei einem
OpenID-Connect-Anbieter, zum Beispiel Keycloak. Die Anmeldung mit Name und
Passwort bleibt daneben möglich.

Beim ersten Anmelden über den Anbieter entsteht ein Benutzer mit dem Namen vom
Anbieter (`preferred_username`). Trägt den Namen aber schon ein bestehendes
Konto, wird es nicht allein über den Namen verbunden – sonst käme jemand mit
dem Anbieterkonto ANNA ohne Passwort ins lokale Konto anna. Die Person weist
sich aus, indem sie ihr Homecloud-Passwort eingibt; wer ohnehin schon als
dieses Konto angemeldet ist, wird direkt verbunden. Mit `allowed_users` lässt
sich die Anmeldung auf bestimmte Namen beschränken. Der Anbieter braucht als
Weiterleitungs-URL die Adresse aus `redirect_url` auf die Sekunde genau, z. B.
`http://192.168.1.10:8080/oidc/callback`.

`Abmelden` beendet standardmäßig auch die Sitzung beim Anbieter (`logout = true`);
die Rückkehradresse `…/login` muss beim Anbieter als „Post logout redirect
URI" eingetragen sein. Mit `logout = false` bleibt der Browser dort angemeldet
und der nächste Klick auf den Knopf meldet sofort wieder an.

Mit `only = true` im Abschnitt `[oidc]` verschwindet das Formular mit Name und
Passwort ganz: Die Login-Seite führt dann direkt zum Anbieter und bietet nur
dort noch Ausweichmöglichkeiten. Fällt der Anbieter aus – schon beim Start
oder später im Betrieb –, bleibt über `…/login?password` der Weg zum Formular
erhalten; ein kleiner Hinweis auf der Login-Seite weist darauf hin.

## Kalender

Termine liegen als iCalendar-Text (RFC 5545) in der Datenbank. Das Programm ist
selbst CalDAV-Server (RFC 4791) unter `/dav/`; Handy und PC gleichen in beide
Richtungen ab. Im Widget unter „Handy und PC verbinden“ stehen Adresse und
Benutzername, dort bekommt jedes Gerät ein eigenes App-Passwort, das sich einzeln
widerrufen lässt. Das Login-Passwort gilt für CalDAV nicht.

- `/dav/termine.ics`: alle Termine zum Abonnieren, mit denselben Zugangsdaten
- Import und Export von `.ics`-Dateien: im Widget unter „Einstellungen“
- Feiertage und besondere Tage berechnet das Programm selbst. Schulferien holt es
  von [OpenHolidays](https://www.openholidaysapi.org/), höchstens einmal im Monat je
  Jahr; übertragen werden nur Bundesland und Jahr.
- Die Zeitzone steht in der Konfiguration (`timezone`, Standard `Europe/Berlin`).

Ohne HTTPS gehen App-Passwörter unverschlüsselt durchs Netz. Den Abgleich daher nur
im Heimnetz oder über ein VPN nutzen.

## KI-Zugang

KI-Programme können auf Kalender und Notizen zugreifen, über den offenen Standard
Model Context Protocol (MCP). Das ist an keinen Anbieter gebunden: Nötig ist ein
Programm, das MCP über „Streamable HTTP“ mit eigenem `Authorization`-Header
unterstützt. Ohne angelegten Zugang ist die Schnittstelle gesperrt.

1. In Homecloud oben auf „KI“ gehen (am Handy: im Kalender „KI verbinden“), einen
   Zugang anlegen und die Rechte für Kalender und Notizen wählen.
2. Adresse und Schlüssel im Programm eintragen. Für Claude Code, Gemini CLI, Codex
   und Programme mit `mcp.json` wie LM Studio zeigt die Seite fertige Vorlagen.

Die KI kann lesen und, wenn erlaubt, Termine anlegen und ändern sowie Notizen
anlegen und ergänzen. Löschen kann sie nichts. Jeder Zugang lässt sich einzeln
widerrufen; geänderte Rechte gelten sofort. Welche Werkzeuge benutzt wurden, steht
ohne Inhalte im Protokoll des Dienstes.

- **Heimnetz:** Das Programm muss Homecloud erreichen. Web-Chats, die aus der Cloud
  des Anbieters zugreifen, etwa ChatGPT oder claude.ai, kommen nicht ins Heimnetz.
- **Verschlüsselung:** Der Schlüssel geht wie bei den Kalender-Apps im Heimnetz
  unverschlüsselt über die Leitung. Von unterwegs deshalb nur per VPN nutzen.
- **Auf dem Pi selbst:** Ein KI-Programm, das dort Befehle ausführen darf, gehört in
  einen eigenen Linux-Benutzer ohne `sudo`. Sonst gelten die Grenzen dieses Zugangs
  für es nicht.

## Dateien

Das Widget zeigt einen Ordner des Servers, zum Beispiel den, den auch Samba
freigibt. Beides geht gleichzeitig. Eingestellt wird es in der Konfiguration im
Abschnitt `[files]`, dort ist jeder Wert erklärt. Ein Beispiel:

```toml
[files]
path = "/mnt/usb-share"
protected = ["Jellyfin"]
```

- **Ohne Platte gesperrt:** Mit `require_mount = true` prüft Homecloud vor jeder
  Aktion, ob der Ordner auf einer anderen Platte liegt als das System. Sonst zeigt
  und speichert es nichts.
- **Nichts wird überschrieben:** Gibt es einen Namen schon, heißt die neue Datei
  „Name (2)“.
- **Uploads** lassen sich nach einem Abbruch sieben Tage lang fortsetzen: dieselbe
  Datei im selben Ordner noch einmal auswählen.
- **Papierkorb und laufende Uploads** liegen im versteckten Ordner `.homecloud` auf
  derselben Platte. Über das Netzlaufwerk Gelöschtes landet nicht im Papierkorb.
- **Rechte:** Der Benutzer `homecloud` muss in den Ordner schreiben dürfen, am
  besten über eine gemeinsame Gruppe. Ordner unter `/home` sieht der Dienst nicht.
- Wird die Platte erst nach dem Start eingesteckt, danach
  `sudo systemctl restart homecloud` ausführen.

### Netzlaufwerk ohne Platte sperren

Samba selbst merkt nicht, wenn die Platte fehlt, und schreibt dann auf die
Systemplatte. Dagegen hilft, den leeren Ordner unter der Platte einmalig zu
sperren, auch für root:

```bash
sudo umount /mnt/usb-share
sudo ls -A /mnt/usb-share        # muss leer sein
sudo chattr +i /mnt/usb-share    # rückgängig: chattr -i
sudo mount /mnt/usb-share
```

### Jellyfin auf einen eigenen Bereich beschränken

Reihenfolge: Jellyfin anhalten, Ordner verschieben, Container neu anlegen. Im
Installationsskript wird dafür aus

```text
-v /mnt/usb-share:/media:Z
```

diese Zeile (`ro`: Jellyfin darf nur lesen):

```text
-v /mnt/usb-share/Jellyfin:/media:ro
```

Aus `/mnt/usb-share/Filme` wird `/mnt/usb-share/Jellyfin/Filme`. Im Container bleibt
es `/media/Filme`, die Bibliotheken müssen also nicht geändert werden.

## Wake on LAN

Das Widget hält die Geräte bereit, die per MAGIC-Paket aufwachen sollen. Unter
“Geräte bearbeiten” liegt ein Knopf “Geräte suchen”: Er listet alles, was
zuletzt im Netz unterwegs war (die Nachbartabelle des Rechners), samt Namen und
Symbol. Der Gerätetyp wird bestmöglich geraten: aus Namen (Router-DNS und
mDNS), aus SSDP-Gerätebeschreibungen, aus offenen Ports (22/3389/445) und
schließlich aus der Herstellergruppe der MAC-Adresse. Die Symbole stammen
von Tabler Icons (MIT) und Simple Icons (CC0), darunter Herstellerlogos wie
das Raspberry-Pi-Logo; im Bearbeiten-Formular lässt sich jedes Symbol frei
setzen. Ein Klick auf “Hinzufügen” nimmt das Gerät in die eigene Liste auf.

- **Wecken** schickt das MAGIC-Paket auf Port 9 an `255.255.255.255` und, falls
  eine IP gespeichert ist, zusätzlich an deren Adressgruppe (`x.y.z.255`, bei
  /24 angenommen).
- Ohne Namen dient die IP-Adresse als Name.
- Der **Punkt** an der Kachel zeigt, ob das Gerät gerade im Netz sichtbar ist.
- Schlafende Geräte sind unsichtbar und tauchen im Scan nicht auf – ihre
  MAC-Adresse trägt man manuell ein. Sie steht meist im Router.
- Geräte mit zufälligen MAC-Adressen (moderne Handy-Einstellung) sind ohne
  Antworten im Netz nicht wiederzuerkennen – einmal selbst benennen. Das
  Symbol-Sprite wird von `tools/wol-icons.py` erzeugt
  (`web/static/wol-icons.svg`, Lizenzhinweise daneben).
- Der Rechner selbst muss Wake-on-LAN einschalten (BIOS/UEFI und
  Netzwerktreiber, unter Linux `ethtool`). MAGIC-Pakete gehen nicht über
  Router hinweg; Homecloud und Zielgerät sollten im selben Netz hängen.

## Auf dem Pi

`make deploy` legt beim ersten Mal den Systembenutzer `homecloud`, die
Konfiguration und den systemd-Dienst an. Voraussetzung ist ein SSH-Zugang mit
`sudo`-Rechten. Danach läuft die Seite unter `http://<pi>:8080`.

Benutzer anlegen:

```bash
sudo -u homecloud homecloud -config /etc/homecloud/config.toml useradd max
```

- Datenbank: `/srv/homecloud/homecloud.db`. Der Ordner soll laut Plan auf der
  externen Platte liegen, also vor der Installation dort einhängen.
- Konfiguration: `/etc/homecloud/config.toml` (wird beim Aktualisieren nicht überschrieben)
- Logs: `journalctl -u homecloud -f`
