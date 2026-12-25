-- Anmeldung über einen externen Anbieter (OpenID Connect): oidc_subject ist
-- die beständige "sub" des dortigen Kontos. Wer nur dort angemeldet ist, hat
-- in password_hash einen zufälligen Wert, den niemand kennen kann. Die sub
-- unterscheidet laut OpenID Connect Groß- und Kleinschreibung, darum kein
-- COLLATE NOCASE. SQLite erlaubt kein UNIQUE in ALTER TABLE, daher ein
-- eigener Index.
ALTER TABLE users ADD COLUMN oidc_subject TEXT;
CREATE UNIQUE INDEX users_oidc_subject ON users (oidc_subject);
