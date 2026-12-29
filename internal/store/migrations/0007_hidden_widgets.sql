-- Ausgeblendete Widgets behalten Inhalt, Einstellungen, Größe und Platz.
ALTER TABLE widget_instances ADD COLUMN hidden INTEGER NOT NULL DEFAULT 0;
