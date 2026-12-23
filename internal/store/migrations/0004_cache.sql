-- Antworten fremder Dienste, damit sie nicht bei jedem Aufruf abgefragt werden
CREATE TABLE cache (
    key        TEXT PRIMARY KEY,
    value      TEXT NOT NULL,
    expires_at INTEGER NOT NULL -- Unix-Zeit
);
