CREATE TABLE settings (key TEXT PRIMARY KEY, value TEXT NOT NULL);
CREATE TABLE sessions (hash TEXT PRIMARY KEY, expires_at TIMESTAMPTZ NOT NULL);

CREATE TABLE projects (
	id TEXT PRIMARY KEY, name TEXT NOT NULL,
	default_from TEXT NOT NULL DEFAULT '',
	created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE TABLE api_keys (
	id TEXT PRIMARY KEY,
	project_id TEXT NOT NULL REFERENCES projects ON DELETE CASCADE,
	name TEXT NOT NULL, hash TEXT NOT NULL UNIQUE, hint TEXT NOT NULL,
	created_at TIMESTAMPTZ NOT NULL DEFAULT now(), last_used_at TIMESTAMPTZ
);
CREATE INDEX ON api_keys (project_id);
CREATE TABLE senders (
	project_id TEXT NOT NULL REFERENCES projects ON DELETE CASCADE,
	name TEXT NOT NULL, status TEXT NOT NULL, records JSONB NOT NULL,
	created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
	PRIMARY KEY (project_id, name)
);
CREATE TABLE destinations (
	project_id TEXT NOT NULL REFERENCES projects ON DELETE CASCADE,
	channel TEXT NOT NULL, name TEXT NOT NULL, url TEXT NOT NULL,
	PRIMARY KEY (project_id, channel, name)
);
CREATE TABLE subscriptions (
	endpoint TEXT PRIMARY KEY,
	project_id TEXT NOT NULL REFERENCES projects ON DELETE CASCADE,
	person TEXT NOT NULL, p256dh TEXT NOT NULL, auth TEXT NOT NULL
);
CREATE INDEX ON subscriptions (project_id, person);

CREATE TABLE messages (
	seq BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
	id TEXT NOT NULL UNIQUE,
	project_id TEXT NOT NULL REFERENCES projects ON DELETE CASCADE,
	idempotency_key TEXT,
	channel TEXT NOT NULL,
	sender TEXT NOT NULL, recipients JSONB NOT NULL, cc JSONB NOT NULL, bcc JSONB NOT NULL, reply_to JSONB NOT NULL,
	subject TEXT NOT NULL, html TEXT NOT NULL, text TEXT NOT NULL, url TEXT NOT NULL,
	status TEXT NOT NULL DEFAULT 'queued',
	error TEXT NOT NULL DEFAULT '',
	provider_id TEXT NOT NULL DEFAULT '',
	attempts INT NOT NULL DEFAULT 0,
	-- While a message is being sent, this is the end of the lease: past it, the
	-- instance that took the message is dead and another one takes it.
	next_attempt_at TIMESTAMPTZ NOT NULL DEFAULT now(),
	expires_at TIMESTAMPTZ NOT NULL,
	created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
	UNIQUE (project_id, idempotency_key)
);
CREATE INDEX messages_queue ON messages (channel, next_attempt_at) WHERE status IN ('queued', 'sending');
CREATE INDEX ON messages (project_id, seq);
CREATE INDEX ON messages (created_at);
CREATE TABLE events (
	seq BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
	id TEXT NOT NULL UNIQUE,
	message_id TEXT NOT NULL REFERENCES messages (id) ON DELETE CASCADE,
	type TEXT NOT NULL, details JSONB NOT NULL, created_at TIMESTAMPTZ NOT NULL
);
CREATE INDEX ON events (message_id);

CREATE TABLE webhooks (
	id TEXT PRIMARY KEY,
	project_id TEXT NOT NULL REFERENCES projects ON DELETE CASCADE,
	url TEXT NOT NULL, secret TEXT NOT NULL,
	created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
	last_error TEXT NOT NULL DEFAULT '', last_success_at TIMESTAMPTZ
);
CREATE INDEX ON webhooks (project_id);
CREATE TABLE deliveries (
	id TEXT PRIMARY KEY,
	webhook_id TEXT NOT NULL REFERENCES webhooks ON DELETE CASCADE,
	payload TEXT NOT NULL, attempts INT NOT NULL DEFAULT 0,
	next_attempt_at TIMESTAMPTZ NOT NULL DEFAULT now(), -- a lease too, once taken
	expires_at TIMESTAMPTZ NOT NULL
);
CREATE INDEX ON deliveries (next_attempt_at);
CREATE INDEX ON deliveries (webhook_id);
