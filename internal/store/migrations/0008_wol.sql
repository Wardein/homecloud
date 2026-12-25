-- Wake on LAN: die Geräte, die sich jemand auf die Kachel gelegt hat.
-- Die MAC-Adresse ist das eigentliche Ziel; die IP dient nur dazu, den
-- Broadcast an die richtige Adressgruppe zu schicken.
CREATE TABLE wol_devices (
    id           INTEGER PRIMARY KEY,
    instance_id  INTEGER NOT NULL REFERENCES widget_instances (id) ON DELETE CASCADE,
    name         TEXT NOT NULL,
    icon         TEXT NOT NULL, -- Emoji, leer: Symbol nach Geräteart
    mac          TEXT NOT NULL, -- klein und mit Doppelpunkten
    ip           TEXT NOT NULL DEFAULT '', -- letzte bekannte IPv4, optional
    port         INTEGER NOT NULL DEFAULT 9,
    sort         INTEGER NOT NULL,
    UNIQUE (instance_id, mac)
);
CREATE INDEX wol_devices_instance ON wol_devices (instance_id, sort);
