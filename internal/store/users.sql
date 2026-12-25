-- People log in with a name and a password. The password of before is for "admin".
CREATE TABLE users (
	name TEXT PRIMARY KEY, password TEXT NOT NULL,
	created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);
INSERT INTO users (name, password) SELECT 'admin', value FROM settings WHERE key = 'password';
DELETE FROM settings WHERE key = 'password';
DELETE FROM sessions;
ALTER TABLE sessions ADD user_name TEXT NOT NULL REFERENCES users ON DELETE CASCADE;

-- A sender belongs to one project: the first one to have verified it keeps it.
DELETE FROM senders a USING senders b WHERE a.name = b.name
	AND (a.status <> 'verified', a.created_at, a.project_id) > (b.status <> 'verified', b.created_at, b.project_id);
ALTER TABLE senders DROP CONSTRAINT senders_pkey, ADD PRIMARY KEY (name);
CREATE INDEX ON senders (project_id);
