-- Who hears about the problems of a project, from which level up.
CREATE TABLE alert_channels (
	id TEXT PRIMARY KEY,
	project_id TEXT NOT NULL REFERENCES projects ON DELETE CASCADE,
	channel TEXT NOT NULL, recipient TEXT NOT NULL, level TEXT NOT NULL,
	last_error TEXT NOT NULL DEFAULT '',
	UNIQUE (project_id, channel, recipient)
);
-- One row per kind of problem: what happens again is counted, then told at once.
CREATE TABLE alerts (
	project_id TEXT NOT NULL REFERENCES projects ON DELETE CASCADE,
	topic TEXT NOT NULL, level TEXT NOT NULL, title TEXT NOT NULL, text TEXT NOT NULL,
	count INT NOT NULL DEFAULT 1, -- not told yet
	due_at TIMESTAMPTZ NOT NULL DEFAULT now(), -- a lease too, once taken
	PRIMARY KEY (project_id, topic)
);
CREATE INDEX ON alerts (due_at) WHERE count > 0;
ALTER TABLE messages ADD alert BOOLEAN NOT NULL DEFAULT false;
CREATE TABLE whatsapp (
	project_id TEXT PRIMARY KEY REFERENCES projects ON DELETE CASCADE,
	phone_id TEXT NOT NULL, token TEXT NOT NULL, template TEXT NOT NULL, language TEXT NOT NULL
);
