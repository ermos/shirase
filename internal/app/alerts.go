package app

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/ermos/shirase/internal/store"
)

// alertQuiet is how long the same alert is only counted after it was told.
const alertQuiet = 15 * time.Minute

func (a *App) alertLoop(ctx context.Context) {
	for ctx.Err() == nil {
		err := a.tellNextAlert()
		if err == nil {
			continue
		}
		if !errors.Is(err, store.ErrNotFound) {
			log.Printf("send alerts: %v", err)
		}
		sleep(ctx, 2*time.Second)
	}
}

// tellNextAlert returns store.ErrNotFound when there is nothing to tell.
func (a *App) tellNextAlert() error {
	alert, err := a.store.ClaimAlert(lease)
	if err != nil {
		return err
	}
	project, err := a.store.Project(alert.ProjectID)
	if err != nil {
		return err
	}
	channels, err := a.store.AlertChannels(alert.ProjectID)
	if err != nil {
		return err
	}
	var messages []store.Message
	problems := map[string]string{}
	for _, c := range channels {
		if !hears(c, alert.Level) {
			continue
		}
		m := alertMessage(project, c, alert)
		var refusal *httpError
		if err := a.bricks[c.Channel].check(&m); errors.As(err, &refusal) {
			problems[c.ID] = refusal.Message
			continue
		} else if err != nil {
			return err // tried again after the lease
		}
		messages = append(messages, m)
	}
	return a.store.FinishAlert(alert, alertQuiet, messages, problems)
}

func hears(c store.AlertChannel, level string) bool {
	return slices.Index(store.Levels, c.Level) <= slices.Index(store.Levels, level)
}

// alertTitle is the title given by the app, or says what happened to its messages.
func alertTitle(a store.Alert) string {
	if a.Title != "" {
		if a.Count > 1 {
			return fmt.Sprintf("%s (%d times)", a.Title, a.Count)
		}
		return a.Title
	}
	channel, kind, _ := strings.Cut(a.Topic, ".")
	what := map[string]string{
		"email": "email", "sms": "SMS", "slack": "Slack message", "discord": "Discord message",
		"whatsapp": "WhatsApp message", "push": "push notification", "webhook": "webhook call",
	}[channel]
	if a.Count > 1 && channel != "sms" {
		what += "s"
	}
	did := map[string]string{
		"failed": "failed", "bounced": "bounced", "complained": "marked as spam",
		"delayed": "delayed, still trying", "recovered": "sent after a delay",
	}[kind]
	return fmt.Sprintf("%d %s %s", a.Count, what, did)
}

func alertMessage(p store.Project, c store.AlertChannel, a store.Alert) store.Message {
	level := map[string]string{"info": "Info", "warn": "Warning", "error": "Error"}[a.Level]
	title, text := alertTitle(a), a.Text
	if a.Count > 1 && a.Title == "" {
		text = "Last one: " + text
	}
	name := strings.Join(strings.Fields(p.Name), " ")
	m := store.Message{
		ProjectID: p.ID, Channel: c.Channel, To: store.List{c.To}, Alert: true, ExpiresAt: time.Now().Add(defaultTTL),
	}
	switch c.Channel {
	case "email":
		m.Subject, m.Text = fmt.Sprintf("[%s] %s: %s", name, level, title), strings.TrimSpace(title+"\n\n"+text)
	case "push":
		m.Subject, m.Text = truncate(fmt.Sprintf("%s: %s", name, title), 150), truncate(text, 400)
		if m.Text == "" {
			m.Text = level
		}
	default:
		m.Text = truncate(strings.TrimSpace(fmt.Sprintf("%s in %s: %s\n%s", level, name, title, text)), 900)
	}
	// What is quoted may come from a stranger, who must not ping the whole team.
	switch c.Channel {
	case "slack":
		m.Text = icons[a.Level] + " " + strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;").Replace(m.Text)
	case "discord":
		m.Text = icons[a.Level] + " " + strings.ReplaceAll(m.Text, "@", "@\u200b")
	}
	return m
}

var icons = map[string]string{"info": "🔵", "warn": "🟠", "error": "🔴"}

func truncate(s string, limit int) string {
	if utf8.RuneCountInString(s) <= limit {
		return s
	}
	return string([]rune(s)[:limit-1]) + "…"
}

func checkLevel(level string) error {
	if !slices.Contains(store.Levels, level) {
		return invalid(`"level" must be info, warn or error.`)
	}
	return nil
}

// raiseAlert is how an app tells its team something, without choosing where.
func (a *App) raiseAlert(_ http.ResponseWriter, r *http.Request) (any, error) {
	var in struct {
		Level string `json:"level"`
		Title string `json:"title"`
		Text  string `json:"text"`
	}
	if err := decode(r, &in); err != nil {
		return nil, err
	}
	if err := checkLevel(in.Level); err != nil {
		return nil, err
	}
	in.Title = strings.TrimSpace(in.Title)
	if in.Title == "" || utf8.RuneCountInString(in.Title) > 200 || strings.ContainsAny(in.Title, "\r\n") {
		return nil, invalid(`"title" must be a single line of at most 200 characters.`)
	}
	if utf8.RuneCountInString(in.Text) > 5000 {
		return nil, invalid(`"text" must have at most 5000 characters.`)
	}
	channels, err := a.store.AlertChannels(projectID(r))
	if err != nil {
		return nil, err
	}
	n := 0
	for _, c := range channels {
		if hears(c, in.Level) {
			n++
		}
	}
	return map[string]int{"channels": n}, a.store.RaiseAlert(projectID(r), in.Level, in.Title, in.Text)
}

func (a *App) saveAlertChannel(_ http.ResponseWriter, r *http.Request) (any, error) {
	var in struct {
		Channel string `json:"channel"`
		To      string `json:"to"`
		Level   string `json:"level"`
	}
	if err := decode(r, &in); err != nil {
		return nil, err
	}
	if err := checkLevel(in.Level); err != nil {
		return nil, err
	}
	b, ok := a.bricks[in.Channel]
	if !ok {
		return nil, invalid("Choose a channel.")
	}
	// Refuse now what could not be told later.
	c := store.AlertChannel{Channel: in.Channel, To: strings.TrimSpace(in.To), Level: in.Level}
	m := testAlert(store.Project{ID: projectID(r)}, c)
	if err := b.check(&m); err != nil {
		return nil, err
	}
	c.To = m.To[0]
	return nil, a.store.SaveAlertChannel(projectID(r), c)
}

func testAlert(p store.Project, c store.AlertChannel) store.Message {
	return alertMessage(p, c, store.Alert{Level: c.Level, Title: "Test alert", Text: "Alerts from Shirase will arrive here.", Count: 1})
}

func (a *App) testAlertChannel(_ http.ResponseWriter, r *http.Request) (any, error) {
	project, err := a.store.Project(projectID(r))
	if err != nil {
		return nil, err
	}
	channels, err := a.store.AlertChannels(project.ID)
	if err != nil {
		return nil, err
	}
	i := slices.IndexFunc(channels, func(c store.AlertChannel) bool { return c.ID == r.PathValue("id") })
	if i < 0 {
		return nil, store.ErrNotFound
	}
	m := testAlert(project, channels[i])
	if err := a.bricks[m.Channel].check(&m); err != nil {
		return nil, err
	}
	id, err := a.store.Enqueue(m)
	return map[string]string{"id": id}, err
}
