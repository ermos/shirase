// Package store keeps everything Shirase knows in PostgreSQL. The queue lives
// there too, so a message accepted by the API survives a crash, and several
// instances can share the work.
package store

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"database/sql/driver"
	_ "embed"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"strings"
	"time"

	_ "github.com/jackc/pgx/v5/stdlib" // the "pgx" driver
)

var ErrNotFound = errors.New("not found")

//go:embed schema.sql
var schema string

//go:embed alerts.sql
var alertsSchema string

//go:embed users.sql
var usersSchema string

// Append only: the position in the list is the schema version.
var migrations = []string{schema, alertsSchema, usersSchema}

type Store struct{ db *sql.DB }

// List accepts a JSON string or an array of strings.
type List []string

func (l *List) UnmarshalJSON(b []byte) error {
	var one string
	if json.Unmarshal(b, &one) == nil {
		*l = nil
		if one != "" {
			*l = List{one}
		}
		return nil
	}
	return json.Unmarshal(b, (*[]string)(l))
}

func (l List) MarshalJSON() ([]byte, error) {
	if l == nil {
		return []byte("[]"), nil
	}
	return json.Marshal([]string(l))
}

func (l List) Value() (driver.Value, error) {
	b, err := l.MarshalJSON()
	return string(b), err
}

func (l *List) Scan(v any) error { return scanJSON(v, (*[]string)(l)) }

func scanJSON(v, into any) error {
	switch v := v.(type) {
	case string:
		return json.Unmarshal([]byte(v), into)
	case []byte:
		return json.Unmarshal(v, into)
	}
	return fmt.Errorf("unexpected JSON column type %T", v)
}

// Project groups what one app sends: its senders, channels, keys and messages.
type Project struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	DefaultFrom string `json:"default_from"`
}

type Message struct {
	Seq            int64     `json:"seq"`
	ID             string    `json:"id"`
	ProjectID      string    `json:"-"`
	IdempotencyKey string    `json:"idempotency_key,omitempty"`
	Channel        string    `json:"channel"`
	From           string    `json:"from"`
	To             List      `json:"to"`
	Cc             List      `json:"cc"`
	Bcc            List      `json:"bcc"`
	ReplyTo        List      `json:"reply_to"`
	Subject        string    `json:"subject"`
	HTML           string    `json:"html,omitempty"`
	Text           string    `json:"text,omitempty"`
	URL            string    `json:"url,omitempty"`
	Status         string    `json:"status"`
	Error          string    `json:"error,omitempty"`
	ProviderID     string    `json:"provider_id,omitempty"`
	Attempts       int       `json:"attempts"`
	NextAttemptAt  time.Time `json:"next_attempt_at"` // only means something while queued
	ExpiresAt      time.Time `json:"expires_at"`
	CreatedAt      time.Time `json:"created_at"`
	Alert          bool      `json:"-"` // tells the team about a problem, see alerts.go
}

type Event struct {
	ID        string          `json:"id"`
	MessageID string          `json:"-"`
	Type      string          `json:"type"`
	Details   json.RawMessage `json:"details"`
	CreatedAt time.Time       `json:"created_at"`
}

type Record struct {
	Type  string `json:"type"`
	Name  string `json:"name"`
	Value string `json:"value"`
}

// Sender is a domain or a single address that SES lets us send from. The SES
// account is shared, so each sender belongs to one project only.
type Sender struct {
	ProjectID string   `json:"-"`
	Name      string   `json:"name"`
	Status    string   `json:"status"` // pending, verified or failed
	Records   []Record `json:"records"`
}

type APIKey struct {
	ID         string     `json:"id"`
	Name       string     `json:"name"`
	Hint       string     `json:"hint"`
	CreatedAt  time.Time  `json:"created_at"`
	LastUsedAt *time.Time `json:"last_used_at"`
}

type Webhook struct {
	ID            string     `json:"id"`
	URL           string     `json:"url"`
	Secret        string     `json:"secret"`
	CreatedAt     time.Time  `json:"created_at"`
	LastError     string     `json:"last_error"`
	LastSuccessAt *time.Time `json:"last_success_at"`
}

// Subscription is a browser that accepted push messages for a person.
type Subscription struct{ Endpoint, P256dh, Auth string }

type Delivery struct {
	ID, WebhookID, URL, Secret, Payload string
	Attempts                            int
	ExpiresAt                           time.Time
}

// Open connects to PostgreSQL, waiting for it to start if needed.
func Open(ctx context.Context, databaseURL string) (*Store, error) {
	db, err := sql.Open("pgx", databaseURL)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(20)
	db.SetMaxIdleConns(10)
	db.SetConnMaxIdleTime(5 * time.Minute)
	for try := 1; ; try++ {
		if err = db.PingContext(ctx); err == nil {
			break
		}
		if try == 30 || ctx.Err() != nil {
			return nil, errors.Join(fmt.Errorf("connect to PostgreSQL: %w", err), db.Close())
		}
		if try == 1 {
			log.Print("waiting for PostgreSQL")
		}
		time.Sleep(time.Second)
	}
	s := &Store{db}
	if err := s.migrate(); err != nil {
		return nil, errors.Join(err, db.Close())
	}
	return s, nil
}

func (s *Store) Close() error { return s.db.Close() }

func (s *Store) Ping(ctx context.Context) error { return s.db.PingContext(ctx) }

func (s *Store) migrate() error {
	return s.tx(func(tx *sql.Tx) error {
		// One instance at a time. The number only has to be ours.
		if _, err := tx.Exec("SELECT pg_advisory_xact_lock(7447273)"); err != nil {
			return err
		}
		if _, err := tx.Exec("CREATE TABLE IF NOT EXISTS schema_version (version INT NOT NULL)"); err != nil {
			return err
		}
		var version int
		if err := tx.QueryRow("SELECT coalesce(max(version), 0) FROM schema_version").Scan(&version); err != nil {
			return err
		}
		for ; version < len(migrations); version++ {
			if _, err := tx.Exec(migrations[version]); err != nil {
				return fmt.Errorf("migration %d: %w", version+1, err)
			}
			if _, err := tx.Exec("INSERT INTO schema_version VALUES ($1)", version+1); err != nil {
				return err
			}
		}
		return nil
	})
}

func (s *Store) tx(fn func(*sql.Tx) error) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	if err := fn(tx); err != nil {
		return errors.Join(err, tx.Rollback())
	}
	return tx.Commit()
}

func query[T any](s *Store, scan func(*sql.Rows, *T) error, q string, args ...any) ([]T, error) {
	rows, err := s.db.Query(q, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := []T{}
	for rows.Next() {
		var v T
		if err := scan(rows, &v); err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

func (s *Store) exec(q string, args ...any) error {
	_, err := s.db.Exec(q, args...)
	return err
}

func (s *Store) execOne(q string, args ...any) error {
	res, err := s.db.Exec(q, args...)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

func notFound(err error) error {
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	}
	return err
}

func Hash(token string) string {
	h := sha256.Sum256([]byte(token))
	return hex.EncodeToString(h[:])
}

// Settings

func (s *Store) Setting(key string) (string, error) {
	var v string
	err := s.db.QueryRow("SELECT value FROM settings WHERE key = $1", key).Scan(&v)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return v, err
}

func (s *Store) SetSetting(key, value string) error {
	return s.exec("INSERT INTO settings VALUES ($1, $2) ON CONFLICT (key) DO UPDATE SET value = excluded.value", key, value)
}

// InitSetting writes a setting only if it has no value yet, and tells whether it did.
func (s *Store) InitSetting(key, value string) (bool, error) {
	err := s.execOne("INSERT INTO settings VALUES ($1, $2) ON CONFLICT DO NOTHING", key, value)
	if errors.Is(err, ErrNotFound) {
		return false, nil
	}
	return err == nil, err
}

// Projects

func (s *Store) CreateProject(name string) (string, error) {
	id := strings.ToLower(rand.Text()[:12])
	return id, s.exec("INSERT INTO projects (id, name) VALUES ($1, $2)", id, name)
}

func (s *Store) Projects() ([]Project, error) {
	return query(s, func(r *sql.Rows, p *Project) error { return r.Scan(&p.ID, &p.Name, &p.DefaultFrom) },
		"SELECT id, name, default_from FROM projects ORDER BY lower(name), id")
}

func (s *Store) Project(id string) (Project, error) {
	p := Project{ID: id}
	err := s.db.QueryRow("SELECT name, default_from FROM projects WHERE id = $1", id).Scan(&p.Name, &p.DefaultFrom)
	return p, notFound(err)
}

func (s *Store) UpdateProject(p Project) error {
	return s.execOne("UPDATE projects SET name = $2, default_from = $3 WHERE id = $1", p.ID, p.Name, p.DefaultFrom)
}

// DeleteProject also deletes all that belongs to the project.
func (s *Store) DeleteProject(id string) error {
	return s.execOne("DELETE FROM projects WHERE id = $1", id)
}

// API keys

func (s *Store) CreateAPIKey(project, name string) (string, error) {
	token := "shirase_" + rand.Text()
	return token, s.exec("INSERT INTO api_keys (id, project_id, name, hash, hint) VALUES ($1, $2, $3, $4, $5)",
		rand.Text(), project, name, Hash(token), token[:12])
}

// UseAPIKey returns the project of a key.
func (s *Store) UseAPIKey(token string) (string, error) {
	var project string
	err := s.db.QueryRow("UPDATE api_keys SET last_used_at = now() WHERE hash = $1 RETURNING project_id", Hash(token)).Scan(&project)
	return project, notFound(err)
}

func (s *Store) APIKeys(project string) ([]APIKey, error) {
	return query(s, func(r *sql.Rows, k *APIKey) error {
		return r.Scan(&k.ID, &k.Name, &k.Hint, &k.CreatedAt, &k.LastUsedAt)
	}, "SELECT id, name, hint, created_at, last_used_at FROM api_keys WHERE project_id = $1 ORDER BY created_at DESC", project)
}

func (s *Store) DeleteAPIKey(project, id string) error {
	return s.execOne("DELETE FROM api_keys WHERE project_id = $1 AND id = $2", project, id)
}

// Senders

const senderColumns = "project_id, name, status, records"

func scanSender(r *sql.Rows, v *Sender) error {
	var records any
	if err := r.Scan(&v.ProjectID, &v.Name, &v.Status, &records); err != nil {
		return err
	}
	return scanJSON(records, &v.Records)
}

// TakenError says which project already has a sender.
type TakenError struct{ Project string }

func (e *TakenError) Error() string { return "this sender belongs to the project " + e.Project }

// covering lists the senders that would cover an address: itself, its domain and
// the parent domains.
func covering(address string) List {
	names := List{address}
	for domain := address[strings.LastIndex(address, "@")+1:]; domain != ""; {
		names = append(names, domain)
		_, domain, _ = strings.Cut(domain, ".")
	}
	return names
}

// CheckSender returns a TakenError if another project has this domain, or the
// domain of this address, or an address on this domain. A subdomain is a domain
// of its own.
func (s *Store) CheckSender(project, name string) error { return checkSender(s.db, project, name) }

func checkSender(db interface {
	QueryRow(string, ...any) *sql.Row
}, project, name string) error {
	q, arg := `SELECT p.id, p.name FROM senders s JOIN projects p ON p.id = s.project_id
		WHERE s.name = $1 OR right(s.name, length($1) + 1) = '@' || $1 ORDER BY p.id = $2 LIMIT 1`, any(name)
	if strings.Contains(name, "@") {
		q, arg = `SELECT p.id, p.name FROM senders s JOIN projects p ON p.id = s.project_id
		WHERE s.name IN (SELECT jsonb_array_elements_text($1::jsonb)) ORDER BY length(s.name) DESC, p.id = $2 LIMIT 1`, covering(name)
	}
	var id string
	var taken TakenError
	err := db.QueryRow(q, arg, project).Scan(&id, &taken.Project)
	if errors.Is(err, sql.ErrNoRows) || err == nil && id == project {
		return nil
	}
	return errors.Join(err, &taken)
}

func (s *Store) AddSender(v Sender) error {
	records, err := json.Marshal(v.Records)
	if err != nil {
		return err
	}
	return s.tx(func(tx *sql.Tx) error {
		// Two projects must not take the same domain at the same time.
		if _, err := tx.Exec("LOCK TABLE senders IN SHARE ROW EXCLUSIVE MODE"); err != nil {
			return err
		}
		if err := checkSender(tx, v.ProjectID, v.Name); err != nil {
			return err
		}
		_, err := tx.Exec(`INSERT INTO senders (project_id, name, status, records) VALUES ($1, $2, $3, $4)
			ON CONFLICT (name) DO UPDATE SET status = excluded.status, records = excluded.records`,
			v.ProjectID, v.Name, v.Status, string(records))
		return err
	})
}

// UpdateSender saves what AWS says of a sender.
func (s *Store) UpdateSender(v Sender) error {
	records, err := json.Marshal(v.Records)
	if err != nil {
		return err
	}
	return s.exec("UPDATE senders SET status = $2, records = $3 WHERE name = $1", v.Name, v.Status, string(records))
}

func (s *Store) Senders(project string) ([]Sender, error) {
	return query(s, scanSender, "SELECT "+senderColumns+" FROM senders WHERE project_id = $1 ORDER BY name", project)
}

func (s *Store) PendingSenders() ([]string, error) {
	return query(s, func(r *sql.Rows, v *string) error { return r.Scan(v) },
		"SELECT name FROM senders WHERE status = 'pending'")
}

func (s *Store) DeleteSender(project, name string) error {
	return s.execOne("DELETE FROM senders WHERE project_id = $1 AND name = $2", project, name)
}

// CanSendFrom reports whether the project has the verified sender closest to the
// address: the address itself, its domain, or a parent domain.
func (s *Store) CanSendFrom(project, address string) (bool, error) {
	var ok bool
	err := s.db.QueryRow(`SELECT coalesce((SELECT project_id = $1 FROM senders WHERE status = 'verified'
		AND name IN (SELECT jsonb_array_elements_text($2::jsonb)) ORDER BY length(name) DESC LIMIT 1), false)`,
		project, covering(strings.ToLower(address))).Scan(&ok)
	return ok, err
}

// Destinations are the Slack and Discord channels, by name.

func (s *Store) SaveDestination(project, channel, name, url string) error {
	return s.exec(`INSERT INTO destinations VALUES ($1, $2, $3, $4)
		ON CONFLICT (project_id, channel, name) DO UPDATE SET url = excluded.url`, project, channel, name, url)
}

// Destinations returns names only: whoever knows the address can post to it.
func (s *Store) Destinations(project, channel string) ([]string, error) {
	return query(s, func(r *sql.Rows, v *string) error { return r.Scan(v) },
		"SELECT name FROM destinations WHERE project_id = $1 AND channel = $2 ORDER BY name", project, channel)
}

func (s *Store) DestinationURL(project, channel, name string) (string, error) {
	var url string
	err := s.db.QueryRow("SELECT url FROM destinations WHERE project_id = $1 AND channel = $2 AND name = $3",
		project, channel, name).Scan(&url)
	return url, notFound(err)
}

func (s *Store) DeleteDestination(project, channel, name string) error {
	return s.execOne("DELETE FROM destinations WHERE project_id = $1 AND channel = $2 AND name = $3", project, channel, name)
}

// Push subscriptions

// SaveSubscription ties a browser to a person, and to nobody else: the next
// person to log in on a shared computer takes it over.
func (s *Store) SaveSubscription(project, person string, v Subscription) error {
	return s.exec(`INSERT INTO subscriptions (endpoint, project_id, person, p256dh, auth) VALUES ($1, $2, $3, $4, $5)
		ON CONFLICT (endpoint) DO UPDATE SET project_id = excluded.project_id, person = excluded.person,
		p256dh = excluded.p256dh, auth = excluded.auth`, v.Endpoint, project, person, v.P256dh, v.Auth)
}

func (s *Store) Subscriptions(project, person string) ([]Subscription, error) {
	return query(s, func(r *sql.Rows, v *Subscription) error { return r.Scan(&v.Endpoint, &v.P256dh, &v.Auth) },
		"SELECT endpoint, p256dh, auth FROM subscriptions WHERE project_id = $1 AND person = $2", project, person)
}

func (s *Store) CountSubscriptions(project string) (int, error) {
	var n int
	err := s.db.QueryRow("SELECT count(*) FROM subscriptions WHERE project_id = $1", project).Scan(&n)
	return n, err
}

func (s *Store) DeleteSubscription(endpoint string) error {
	return s.exec("DELETE FROM subscriptions WHERE endpoint = $1", endpoint)
}

// Messages

const messageColumns = `seq, id, project_id, coalesce(idempotency_key, ''), channel, sender, recipients, cc, bcc, reply_to,
	subject, html, text, url, status, error, provider_id, attempts, next_attempt_at, expires_at, created_at, alert`

func scanMessage(row interface{ Scan(...any) error }, m *Message) error {
	return row.Scan(&m.Seq, &m.ID, &m.ProjectID, &m.IdempotencyKey, &m.Channel, &m.From, &m.To, &m.Cc, &m.Bcc, &m.ReplyTo,
		&m.Subject, &m.HTML, &m.Text, &m.URL, &m.Status, &m.Error, &m.ProviderID, &m.Attempts, &m.NextAttemptAt, &m.ExpiresAt, &m.CreatedAt, &m.Alert)
}

// Enqueue stores a message to send and returns its id. With an idempotency key
// that the project already used, it returns the id of the first message instead.
func (s *Store) Enqueue(m Message) (id string, err error) {
	err = s.tx(func(tx *sql.Tx) error {
		id, err = enqueue(tx, m)
		return err
	})
	return id, err
}

func enqueue(tx *sql.Tx, m Message) (string, error) {
	id := rand.Text()
	key := sql.NullString{String: m.IdempotencyKey, Valid: m.IdempotencyKey != ""}
	_, err := tx.Exec(`INSERT INTO messages
		(id, project_id, idempotency_key, channel, sender, recipients, cc, bcc, reply_to, subject, html, text, url, expires_at, alert)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15)
		ON CONFLICT (project_id, idempotency_key) DO NOTHING`,
		id, m.ProjectID, key, m.Channel, m.From, m.To, m.Cc, m.Bcc, m.ReplyTo, m.Subject, m.HTML, m.Text, m.URL, m.ExpiresAt, m.Alert)
	if err == nil && key.Valid {
		err = tx.QueryRow("SELECT id FROM messages WHERE project_id = $1 AND idempotency_key = $2", m.ProjectID, key).Scan(&id)
	}
	return id, err
}

// Claim takes the next message to send on a channel, or returns ErrNotFound if
// none is due. If the message is still being sent when the lease ends, it is
// claimed again. It may then go out twice: better than never.
func (s *Store) Claim(channel string, lease time.Duration) (Message, error) {
	var m Message
	err := scanMessage(s.db.QueryRow(`UPDATE messages SET status = 'sending', attempts = attempts + 1, next_attempt_at = $2
		WHERE seq = (
			SELECT seq FROM messages WHERE channel = $1 AND status IN ('queued', 'sending') AND next_attempt_at <= now()
			ORDER BY next_attempt_at LIMIT 1 FOR UPDATE SKIP LOCKED
		) RETURNING `+messageColumns, channel, time.Now().Add(lease)), &m)
	return m, notFound(err)
}

// slowAfter is the number of failed attempts, about 2 minutes, that is worth an alert.
const slowAfter = 3

// RetryLater puts back a claimed message in the queue.
func (s *Store) RetryLater(m Message, reason string, after time.Duration) error {
	return s.tx(func(tx *sql.Tx) error {
		if _, err := tx.Exec("UPDATE messages SET status = 'queued', error = $2, next_attempt_at = $3 WHERE id = $1 AND status = 'sending'",
			m.ID, reason, time.Now().Add(after)); err != nil {
			return err
		}
		if m.Attempts != slowAfter {
			return nil
		}
		return raiseFor(tx, m, "delayed", reason)
	})
}

// RetryFailed queues again one failed message, or without an id those of the
// last 7 days, and returns how many.
func (s *Store) RetryFailed(project, id string, ttl time.Duration) (int64, error) {
	res, err := s.db.Exec(`UPDATE messages SET status = 'queued', error = '', attempts = 0, next_attempt_at = now(), expires_at = $3
		WHERE project_id = $1 AND status = 'failed' AND (id = $2 OR $2 = '' AND created_at > now() - interval '7 days')`, project, id, time.Now().Add(ttl))
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// Message finds a message by its id or by its idempotency key, with its events,
// oldest first.
func (s *Store) Message(project, id, idempotencyKey string) (Message, []Event, error) {
	var m Message
	err := scanMessage(s.db.QueryRow("SELECT "+messageColumns+` FROM messages
		WHERE project_id = $1 AND CASE WHEN $2 <> '' THEN id = $2 ELSE idempotency_key = $3 END`, project, id, idempotencyKey), &m)
	if err != nil {
		return m, nil, notFound(err)
	}
	events, err := query(s, func(r *sql.Rows, v *Event) error {
		var details any
		if err := r.Scan(&v.ID, &v.Type, &details, &v.CreatedAt); err != nil {
			return err
		}
		return scanJSON(details, &v.Details)
	}, "SELECT id, type, details, created_at FROM events WHERE message_id = $1 ORDER BY created_at, seq", m.ID)
	return m, events, err
}

type Filter struct {
	Search, Channel, Status string
	Before                  int64 // seq of the last message already seen, 0 to start
	Limit                   int
}

// Messages lists messages without their bodies, newest first.
func (s *Store) Messages(project string, f Filter) ([]Message, error) {
	like := "%" + strings.NewReplacer(`\`, `\\`, "%", `\%`, "_", `\_`).Replace(f.Search) + "%"
	columns := strings.Replace(messageColumns, "html, text, url", "'', left(text, 200), ''", 1)
	return query(s, func(r *sql.Rows, m *Message) error { return scanMessage(r, m) },
		"SELECT "+columns+` FROM messages WHERE project_id = $1
		AND ($2 = 0 OR seq < $2) AND ($3 = '' OR status = $3) AND ($4 = '' OR channel = $4)
		AND ($5 = '%%' OR subject ILIKE $5 OR text ILIKE $5 OR recipients::text ILIKE $5) ORDER BY seq DESC LIMIT $6`,
		project, f.Before, f.Status, f.Channel, like, f.Limit)
}

// Counts returns the number of messages per status since a date.
func (s *Store) Counts(project string, since time.Time) (map[string]int, error) {
	type row struct {
		status string
		n      int
	}
	rows, err := query(s, func(r *sql.Rows, v *row) error { return r.Scan(&v.status, &v.n) },
		"SELECT status, count(*) FROM messages WHERE project_id = $1 AND created_at >= $2 GROUP BY status", project, since)
	counts := map[string]int{}
	for _, r := range rows {
		counts[r.status] = r.n
	}
	return counts, err
}

func (s *Store) Purge(before time.Time) error {
	return s.exec("DELETE FROM messages WHERE created_at < $1 AND status NOT IN ('queued', 'sending')", before)
}

// SES events come in any order, so a status only ever moves up this scale.
const statusRank = `CASE %s WHEN 'queued' THEN 0 WHEN 'sending' THEN 1 WHEN 'sent' THEN 2
	WHEN 'delivered' THEN 3 WHEN 'bounced' THEN 4 WHEN 'failed' THEN 4 WHEN 'complained' THEN 5 ELSE -1 END`

// AddEvent records an event, moves the message to its new status and queues a
// call to each webhook of the project, tried for webhookTTL. An event already
// seen, or about an unknown message, is ignored. providerID is kept if not empty.
func (s *Store) AddEvent(ev Event, reason, providerID string, webhookTTL time.Duration) error {
	return s.tx(func(tx *sql.Tx) error {
		var m Message
		err := scanMessage(tx.QueryRow("SELECT "+messageColumns+" FROM messages WHERE id = $1 FOR UPDATE", ev.MessageID), &m)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		res, err := tx.Exec("INSERT INTO events (id, message_id, type, details, created_at) VALUES ($1, $2, $3, $4, $5) ON CONFLICT DO NOTHING",
			ev.ID, ev.MessageID, ev.Type, string(ev.Details), ev.CreatedAt)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return nil
		}
		_, err = tx.Exec("UPDATE messages SET status = $1::text, error = $2 WHERE id = $3 AND "+
			fmt.Sprintf(statusRank, "$1::text")+" > "+fmt.Sprintf(statusRank, "status"), ev.Type, reason, m.ID)
		if err != nil {
			return err
		}
		if providerID != "" {
			if _, err := tx.Exec("UPDATE messages SET provider_id = $1 WHERE id = $2", providerID, m.ID); err != nil {
				return err
			}
		}
		if m.Alert { // the apps did not send it, so their webhooks do not hear of it
			_, err := tx.Exec("UPDATE alert_channels SET last_error = $4 WHERE project_id = $1 AND channel = $2 AND recipient = $3",
				m.ProjectID, m.Channel, m.To[0], reason)
			return err
		}
		kind := ev.Type
		if kind == "sent" && m.Attempts > slowAfter {
			kind = "recovered"
		}
		if kind != "delayed" { // the mailbox is slow, not us
			if err := raiseFor(tx, m, kind, reason); err != nil {
				return err
			}
		}
		payload, err := json.Marshal(map[string]any{
			"type": "message." + ev.Type, "created_at": ev.CreatedAt,
			"data": map[string]any{"message_id": m.ID, "idempotency_key": m.IdempotencyKey, "channel": m.Channel,
				"from": m.From, "to": m.To, "subject": m.Subject, "error": reason, "details": ev.Details},
		})
		if err != nil {
			return err
		}
		_, err = tx.Exec(`INSERT INTO deliveries (id, webhook_id, payload, expires_at)
			SELECT 'msg_' || replace(gen_random_uuid()::text, '-', ''), id, $1, $2 FROM webhooks WHERE project_id = $3`,
			string(payload), time.Now().Add(webhookTTL), m.ProjectID)
		return err
	})
}

// Webhooks

func (s *Store) CreateWebhook(project, url string) error {
	secret := make([]byte, 32)
	_, _ = rand.Read(secret) // never fails, see its documentation
	return s.exec("INSERT INTO webhooks (id, project_id, url, secret) VALUES ($1, $2, $3, $4)",
		rand.Text(), project, url, "whsec_"+base64.StdEncoding.EncodeToString(secret))
}

func (s *Store) Webhooks(project string) ([]Webhook, error) {
	return query(s, func(r *sql.Rows, w *Webhook) error {
		return r.Scan(&w.ID, &w.URL, &w.Secret, &w.CreatedAt, &w.LastError, &w.LastSuccessAt)
	}, "SELECT id, url, secret, created_at, last_error, last_success_at FROM webhooks WHERE project_id = $1 ORDER BY created_at", project)
}

func (s *Store) DeleteWebhook(project, id string) error {
	return s.execOne("DELETE FROM webhooks WHERE project_id = $1 AND id = $2", project, id)
}

// ClaimDeliveries takes webhook calls to make, for the time of the lease.
func (s *Store) ClaimDeliveries(limit int, lease time.Duration) ([]Delivery, error) {
	return query(s, func(r *sql.Rows, d *Delivery) error {
		return r.Scan(&d.ID, &d.WebhookID, &d.URL, &d.Secret, &d.Payload, &d.Attempts, &d.ExpiresAt)
	}, `UPDATE deliveries d SET attempts = attempts + 1, next_attempt_at = $2 FROM webhooks w
		WHERE w.id = d.webhook_id AND d.id IN (
			SELECT id FROM deliveries WHERE next_attempt_at <= now() ORDER BY next_attempt_at LIMIT $1 FOR UPDATE SKIP LOCKED
		) RETURNING d.id, w.id, w.url, w.secret, d.payload, d.attempts, d.expires_at`, limit, time.Now().Add(lease))
}

func (s *Store) DeliveryDone(d Delivery) error {
	return s.tx(func(tx *sql.Tx) error {
		if _, err := tx.Exec("DELETE FROM deliveries WHERE id = $1", d.ID); err != nil {
			return err
		}
		_, err := tx.Exec("UPDATE webhooks SET last_error = '', last_success_at = now() WHERE id = $1", d.WebhookID)
		return err
	})
}

// DeliveryFailed plans another try, or drops the call when retryAfter is 0.
func (s *Store) DeliveryFailed(d Delivery, reason string, retryAfter time.Duration) error {
	return s.tx(func(tx *sql.Tx) error {
		var err error
		if retryAfter == 0 {
			_, err = tx.Exec("DELETE FROM deliveries WHERE id = $1", d.ID)
		} else {
			_, err = tx.Exec("UPDATE deliveries SET next_attempt_at = $2 WHERE id = $1", d.ID, time.Now().Add(retryAfter))
		}
		if err != nil {
			return err
		}
		var project string
		err = tx.QueryRow("UPDATE webhooks SET last_error = $2 WHERE id = $1 RETURNING project_id", d.WebhookID, reason).Scan(&project)
		if errors.Is(err, sql.ErrNoRows) || err == nil && retryAfter > 0 {
			return nil
		}
		if err != nil {
			return err
		}
		return raise(tx, Alert{ProjectID: project, Topic: "webhook.failed", Level: "error", Text: d.URL + ": " + reason})
	})
}
