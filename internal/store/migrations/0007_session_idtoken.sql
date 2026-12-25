-- Für den Abmeldeumweg über den Anbieter (RP-initiated logout) braucht Homecloud
-- beim Abmelden den id_token als Nachweis. Er gilt nur kurz und nur gegenüber
-- Homecloud; wer nur die Datenbank liest, kann damit keine Sitzung übernehmen.
ALTER TABLE sessions ADD COLUMN id_token TEXT;
