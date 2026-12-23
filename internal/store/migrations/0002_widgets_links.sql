CREATE TABLE widget_instances (
    id      INTEGER PRIMARY KEY,
    user_id INTEGER NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    type    TEXT NOT NULL,
    x       INTEGER NOT NULL,
    y       INTEGER NOT NULL,
    w       INTEGER NOT NULL,
    h       INTEGER NOT NULL,
    config  TEXT NOT NULL -- JSON, Inhalt bestimmt das Widget
);
CREATE INDEX widget_instances_user ON widget_instances (user_id);

-- Welche Widget-Typen ein Benutzer schon automatisch bekommen hat. Neue Typen
-- erscheinen dadurch genau einmal von selbst, entfernte kommen nicht zurück.
CREATE TABLE widget_defaults (
    user_id INTEGER NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    type    TEXT NOT NULL,
    PRIMARY KEY (user_id, type)
);

CREATE TABLE links (
    id           INTEGER PRIMARY KEY,
    instance_id  INTEGER NOT NULL REFERENCES widget_instances (id) ON DELETE CASCADE,
    name         TEXT NOT NULL,
    url          TEXT NOT NULL,
    icon         TEXT NOT NULL,
    check_status INTEGER NOT NULL, -- 1: Erreichbarkeit anzeigen
    sort         INTEGER NOT NULL
);
CREATE INDEX links_instance ON links (instance_id, sort);
