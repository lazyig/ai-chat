-- Additive: app sign-in with a Google account (README "앱 로그인").
--
-- An app user is a share link bound to an email (app_email): the person.
-- The first sign-in binds the Google account id (app_subject, stable even
-- if the email changes). The link has one guest session (the person's
-- conversations, never expiring by time); every signed-in device gets its
-- own credential in guest_devices, so a reinstall or a new phone signs in
-- to the same conversations. An older binary ignores these columns and the
-- table (app links then behave as ordinary links nobody holds the secret
-- of; device cookies are not accepted).

-- Bounds only the wait for the table locks (not the run time); the
-- migrator retries on a lock timeout.
SET LOCAL lock_timeout = '5s';

ALTER TABLE share_links ADD COLUMN app_email text CHECK (app_email IS NULL OR (app_email = lower(app_email) AND length(app_email) BETWEEN 3 AND 254));
ALTER TABLE share_links ADD COLUMN app_subject text CHECK (app_subject IS NULL OR length(app_subject) BETWEEN 1 AND 255);
CREATE UNIQUE INDEX share_links_app_email_uq ON share_links (app_email) WHERE app_email IS NOT NULL;
CREATE UNIQUE INDEX share_links_app_subject_uq ON share_links (app_subject) WHERE app_subject IS NOT NULL;

CREATE TABLE guest_devices (
    id           uuid        PRIMARY KEY DEFAULT gen_random_uuid(),
    session_id   uuid        NOT NULL,
    link_id      uuid        NOT NULL,
    secret_hash  bytea       NOT NULL UNIQUE CHECK (octet_length(secret_hash) = 32),
    label        text        NOT NULL DEFAULT '',
    created_at   timestamptz NOT NULL DEFAULT now(),
    last_seen_at timestamptz NOT NULL DEFAULT now(),
    expires_at   timestamptz NOT NULL,
    revoked_at   timestamptz,
    FOREIGN KEY (session_id, link_id) REFERENCES guest_sessions (id, link_id) ON DELETE CASCADE
);
CREATE INDEX guest_devices_session_idx ON guest_devices (session_id, created_at DESC);
