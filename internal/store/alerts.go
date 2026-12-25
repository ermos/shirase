package store

import (
	"crypto/rand"
	"database/sql"
	"strings"
	"time"
)

// Levels, from the least to the most serious.
var Levels = []string{"info", "warn", "error"}

// AlertChannel is told of the alerts of a project, from a level up.
type AlertChannel struct {
	ID        string `json:"id"`
	Channel   string `json:"channel"`
	To        string `json:"to"`
	Level     string `json:"level"`
	LastError string `json:"last_error"`
}

// Alert is something to tell, that happened Count times. The title is empty when
// the topic comes from Shirase itself, such as email.failed.
type Alert struct {
	ProjectID, Topic, Level, Title, Text string
	Count                                int
}

// SaveAlertChannel adds a channel, or changes the level of the one that exists.
func (s *Store) SaveAlertChannel(project string, c AlertChannel) error {
	return s.exec(`INSERT INTO alert_channels (id, project_id, channel, recipient, level) VALUES ($1, $2, $3, $4, $5)
		ON CONFLICT (project_id, channel, recipient) DO UPDATE SET level = excluded.level`,
		rand.Text(), project, c.Channel, c.To, c.Level)
}

func (s *Store) AlertChannels(project string) ([]AlertChannel, error) {
	return query(s, func(r *sql.Rows, c *AlertChannel) error {
		return r.Scan(&c.ID, &c.Channel, &c.To, &c.Level, &c.LastError)
	}, "SELECT id, channel, recipient, level, last_error FROM alert_channels WHERE project_id = $1 ORDER BY channel, recipient", project)
}

func (s *Store) DeleteAlertChannel(project, id string) error {
	return s.execOne("DELETE FROM alert_channels WHERE project_id = $1 AND id = $2", project, id)
}

// BurstDelay lets a burst of failures be told as one number, not as its first one.
var BurstDelay = 10 * time.Second

type execer interface {
	Exec(q string, args ...any) (sql.Result, error)
}

// raise counts one more occurrence of a topic, unless nobody listens.
func raise(db execer, a Alert) error {
	var delay time.Duration
	if a.Title == "" { // an app raises its alerts one by one
		delay = BurstDelay
	}
	_, err := db.Exec(`INSERT INTO alerts (project_id, topic, level, title, text, due_at)
		SELECT $1, $2, $3::text, $4, $5, now() + make_interval(secs => $6) WHERE EXISTS (SELECT 1 FROM alert_channels WHERE project_id = $1
			AND array_position(ARRAY['info', 'warn', 'error'], level) <= array_position(ARRAY['info', 'warn', 'error'], $3::text))
		ON CONFLICT (project_id, topic) DO UPDATE SET count = alerts.count + 1, text = excluded.text,
			due_at = CASE alerts.count WHEN 0 THEN greatest(alerts.due_at, excluded.due_at) ELSE alerts.due_at END`,
		a.ProjectID, a.Topic, a.Level, a.Title, a.Text, delay.Seconds())
	return err
}

// RaiseAlert is for the alerts of the apps. The same one again is only counted.
func (s *Store) RaiseAlert(project, level, title, text string) error {
	return raise(s.db, Alert{ProjectID: project, Topic: "app." + Hash(level+"\n"+title+"\n"+text), Level: level, Title: title, Text: text})
}

// raiseFor tells what an event, or a long delay, means for the people who run the app.
func raiseFor(db execer, m Message, kind, reason string) error {
	level := map[string]string{"failed": "error", "bounced": "warn", "complained": "warn", "delayed": "warn", "recovered": "info"}[kind]
	if level == "" || m.Alert { // an alert about an alert would never end
		return nil
	}
	text := "To " + strings.Join(m.To, ", ")
	if reason != "" {
		text += ": " + reason
	}
	return raise(db, Alert{ProjectID: m.ProjectID, Topic: m.Channel + "." + kind, Level: level, Text: text})
}

// ClaimAlert takes an alert to tell, for the time of the lease.
func (s *Store) ClaimAlert(lease time.Duration) (Alert, error) {
	var a Alert
	err := s.db.QueryRow(`UPDATE alerts SET due_at = $1 WHERE (project_id, topic) = (
			SELECT project_id, topic FROM alerts WHERE count > 0 AND due_at <= now() ORDER BY due_at LIMIT 1 FOR UPDATE SKIP LOCKED
		) RETURNING project_id, topic, level, title, text, count`, time.Now().Add(lease)).
		Scan(&a.ProjectID, &a.Topic, &a.Level, &a.Title, &a.Text, &a.Count)
	return a, notFound(err)
}

// FinishAlert queues the messages that tell an alert, all or none. What happens
// again is then counted for the quiet time before being told. problems says, by
// id, which channels could not be used.
func (s *Store) FinishAlert(a Alert, quiet time.Duration, messages []Message, problems map[string]string) error {
	return s.tx(func(tx *sql.Tx) error {
		if _, err := tx.Exec("UPDATE alerts SET count = count - $3, due_at = $4 WHERE project_id = $1 AND topic = $2",
			a.ProjectID, a.Topic, a.Count, time.Now().Add(quiet)); err != nil {
			return err
		}
		for id, problem := range problems {
			if _, err := tx.Exec("UPDATE alert_channels SET last_error = $2 WHERE id = $1", id, problem); err != nil {
				return err
			}
		}
		for _, m := range messages {
			if _, err := enqueue(tx, m); err != nil {
				return err
			}
		}
		return nil
	})
}

func (s *Store) PurgeAlerts() error {
	return s.exec("DELETE FROM alerts WHERE count = 0 AND due_at < now()")
}

// WhatsApp is the access of a project to the Cloud API of Meta.
type WhatsApp struct {
	PhoneID  string `json:"phone_id"`
	Token    string `json:"token,omitempty"`
	Template string `json:"template"`
	Language string `json:"language"`
}

func (s *Store) SaveWhatsApp(project string, w WhatsApp) error {
	return s.exec(`INSERT INTO whatsapp VALUES ($1, $2, $3, $4, $5) ON CONFLICT (project_id) DO UPDATE SET
		phone_id = excluded.phone_id, token = excluded.token, template = excluded.template, language = excluded.language`,
		project, w.PhoneID, w.Token, w.Template, w.Language)
}

func (s *Store) WhatsApp(project string) (WhatsApp, error) {
	var w WhatsApp
	err := s.db.QueryRow("SELECT phone_id, token, template, language FROM whatsapp WHERE project_id = $1", project).
		Scan(&w.PhoneID, &w.Token, &w.Template, &w.Language)
	return w, notFound(err)
}

func (s *Store) DeleteWhatsApp(project string) error {
	return s.execOne("DELETE FROM whatsapp WHERE project_id = $1", project)
}
