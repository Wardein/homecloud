-- Notizen gehören dem Benutzer, nicht einem Widget: Sie bleiben erhalten, wenn
-- das Notiz-Widget von der Seite entfernt wird.
CREATE TABLE notes (
    id         INTEGER PRIMARY KEY,
    user_id    INTEGER NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    title      TEXT NOT NULL,
    body       TEXT NOT NULL, -- Markdown
    pinned     INTEGER NOT NULL DEFAULT 0,
    updated_at INTEGER NOT NULL -- Unix-Sekunden
);
CREATE INDEX notes_user ON notes (user_id, pinned DESC, updated_at DESC);
