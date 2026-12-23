-- Maßgeblich ist der iCalendar-Text (RFC 5545). starts_at und ends_at dienen
-- nur der Vorauswahl; bei Terminen mit Wiederholung ist ends_at leer.
CREATE TABLE events (
    id         INTEGER PRIMARY KEY,
    user_id    INTEGER NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    name       TEXT NOT NULL, -- Dateiname in der CalDAV-Adresse, vergibt das Gerät
    uid        TEXT NOT NULL,
    etag       TEXT NOT NULL,
    starts_at  INTEGER NOT NULL, -- Unix-Zeit
    ends_at    INTEGER,
    ical       TEXT NOT NULL,
    updated_at INTEGER NOT NULL,
    UNIQUE (user_id, name),
    UNIQUE (user_id, uid)
);
CREATE INDEX events_time ON events (user_id, starts_at);

-- Zugänge für Geräte, die kein Login-Formular kennen, z. B. Kalender-Apps
CREATE TABLE app_passwords (
    id           INTEGER PRIMARY KEY,
    user_id      INTEGER NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    name         TEXT NOT NULL, -- z. B. "Handy"
    hash         TEXT NOT NULL UNIQUE,
    created_at   INTEGER NOT NULL,
    last_used_at INTEGER
);
