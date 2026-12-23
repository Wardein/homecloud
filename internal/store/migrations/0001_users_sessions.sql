CREATE TABLE users (
    id            INTEGER PRIMARY KEY,
    name          TEXT NOT NULL UNIQUE COLLATE NOCASE,
    password_hash TEXT NOT NULL
);

-- token ist der SHA-256-Hash des Cookie-Werts: Wer nur die Datenbank (oder ein
-- Backup) liest, kann damit keine Sitzung übernehmen.
CREATE TABLE sessions (
    token      TEXT PRIMARY KEY,
    user_id    INTEGER NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    expires_at INTEGER NOT NULL -- Unix-Sekunden
);
