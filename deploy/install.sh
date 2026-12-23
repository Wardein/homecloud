#!/bin/bash
# Installiert oder aktualisiert Homecloud auf dem Pi. Wird von `make deploy`
# zusammen mit Binary, Unit und Beispielkonfiguration hochgeladen und gestartet.
set -euo pipefail

if [ "$EUID" -ne 0 ]; then
  echo "Bitte mit sudo ausführen." >&2
  exit 1
fi
cd "$(dirname "$0")"

if ! id homecloud >/dev/null 2>&1; then
  useradd --system --user-group --no-create-home --shell /usr/sbin/nologin homecloud
fi

install -d -m 750 -o homecloud -g homecloud /srv/homecloud
install -m 755 homecloud /usr/local/bin/homecloud
install -m 644 homecloud.service /etc/systemd/system/homecloud.service

# Eine vorhandene Konfiguration bleibt unangetastet.
if [ ! -e /etc/homecloud/config.toml ]; then
  install -d -m 755 /etc/homecloud
  install -m 640 -g homecloud config.example.toml /etc/homecloud/config.toml
fi

# Der Dienst darf nur in seinen Datenordner schreiben. Für das Dateien-Widget
# kommt der Ordner aus der Konfiguration dazu.
files_path=$(homecloud -config /etc/homecloud/config.toml files-path)
drop_in=/etc/systemd/system/homecloud.service.d/files.conf
if [ -n "$files_path" ]; then
  install -d -m 755 "$(dirname "$drop_in")"
  # Das "-" erlaubt den Start auch, wenn der Ordner fehlt. WantsMountsFor wartet
  # auf die Platte, verlangt sie aber nicht (ältere systemd ignorieren es).
  cat > "$drop_in" <<EOF
[Unit]
WantsMountsFor="$files_path"

[Service]
ReadWritePaths="-$files_path"
EOF
  if ! sudo -u homecloud test -w "$files_path"; then
    echo "Hinweis: homecloud darf in $files_path nicht schreiben. Siehe README, Abschnitt Dateien." >&2
  fi
else
  rm -f "$drop_in"
fi

systemctl daemon-reload
systemctl enable homecloud
systemctl restart homecloud
sleep 1
systemctl --no-pager status homecloud
