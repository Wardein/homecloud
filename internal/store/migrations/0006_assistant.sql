-- Zugänge für KI-Programme (MCP). Eine eigene Tabelle, damit so ein Zugang niemals
-- für den CalDAV-Abgleich gilt, und umgekehrt.
CREATE TABLE assistant_access (
    id           INTEGER PRIMARY KEY,
    user_id      INTEGER NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    name         TEXT NOT NULL, -- z. B. "Laptop"
    hash         TEXT NOT NULL UNIQUE,
    calendar     INTEGER NOT NULL DEFAULT 0, -- 0: aus, 1: lesen, 2: lesen und schreiben
    notes        INTEGER NOT NULL DEFAULT 0,
    created_at   INTEGER NOT NULL,
    last_used_at INTEGER
);
