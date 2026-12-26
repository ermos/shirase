// SPDX-License-Identifier: MIT

// Package shirase sends notifications through a Shirase server.
package shirase

import (
	"bytes"
	"context"
	crand "crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// Channels a message can go through.
const (
	Email    = "email"
	SMS      = "sms"
	Slack    = "slack"
	Discord  = "discord"
	WhatsApp = "whatsapp"
	Push     = "push"
)

// Levels of an alert.
const (
	Info = "info"
	Warn = "warn"
	Fail = "error"
)

// Statuses of a message.
const (
	Queued     = "queued"
	Sending    = "sending"
	Sent       = "sent"
	Delivered  = "delivered"
	Bounced    = "bounced"
	Complained = "complained"
	Failed     = "failed"
)

const tries = 5

// Client is safe for concurrent use.
type Client struct {
	url, key string
	http     *http.Client
	wait     time.Duration // before the second try, then doubled
}

// New takes the address of the server, such as https://shirase.example.com, and
// an API key, which says which project is sending.
func New(server, apiKey string) (*Client, error) {
	u, err := url.Parse(strings.TrimSpace(server))
	if err != nil || u.Host == "" || (u.Scheme != "https" && u.Scheme != "http") {
		return nil, errors.New("shirase: the server must be a full address, such as https://shirase.example.com")
	}
	apiKey = strings.TrimSpace(apiKey)
	if apiKey == "" {
		return nil, errors.New("shirase: the API key is missing")
	}
	return &Client{
		url: strings.TrimRight(u.String(), "/") + "/api/v1", key: apiKey, wait: 500 * time.Millisecond,
		http: &http.Client{
			Timeout: 10 * time.Second,
			// A redirected POST becomes a GET: better to fail than to send nothing.
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
	}, nil
}

// Message is what to send. Only Channel and To are common to all the channels:
// the server refuses a field that the channel does not have.
type Message struct {
	Channel string   `json:"channel"`
	To      []string `json:"to"`
	From    string   `json:"from,omitempty"` // the project has a default
	Cc      []string `json:"cc,omitempty"`
	Bcc     []string `json:"bcc,omitempty"`
	ReplyTo []string `json:"reply_to,omitempty"`
	Subject string   `json:"subject,omitempty"`
	HTML    string   `json:"html,omitempty"`
	Text    string   `json:"text,omitempty"`
	URL     string   `json:"url,omitempty"`

	// ExpiresIn is how long the server keeps trying, 24 hours by default.
	ExpiresIn time.Duration `json:"-"`
	// IdempotencyKey is your own reference, such as "welcome-42". The same one
	// never makes two messages, so Send can be called again after an error.
	IdempotencyKey string `json:"-"`
}

// Send returns the id of the message once the server has saved it, which then
// takes care of delivering it.
func (c *Client) Send(ctx context.Context, m Message) (string, error) {
	body := struct {
		Message
		ExpiresIn *int64 `json:"expires_in,omitempty"`
	}{Message: m}
	if m.ExpiresIn != 0 {
		seconds := int64(m.ExpiresIn / time.Second)
		body.ExpiresIn = &seconds
	}
	key := m.IdempotencyKey
	if key == "" {
		key = crand.Text() // our own tries must not make two messages either
	}
	var out struct {
		ID string `json:"id"`
	}
	err := c.do(ctx, http.MethodPost, "/messages", key, body, &out)
	return out.ID, err
}

// Delivery tells what became of a message.
type Delivery struct {
	ID             string    `json:"id"`
	IdempotencyKey string    `json:"idempotency_key"`
	Channel        string    `json:"channel"`
	Status         string    `json:"status"`
	Error          string    `json:"error"` // why the last try failed
	Attempts       int       `json:"attempts"`
	CreatedAt      time.Time `json:"created_at"`
	ExpiresAt      time.Time `json:"expires_at"`
}

// Get follows a message by the id Send returned.
func (c *Client) Get(ctx context.Context, id string) (Delivery, error) {
	var out Delivery
	err := c.do(ctx, http.MethodGet, "/messages/"+url.PathEscape(id), "", nil, &out)
	return out, err
}

// Find follows a message by its IdempotencyKey.
func (c *Client) Find(ctx context.Context, idempotencyKey string) (Delivery, error) {
	var out Delivery
	err := c.do(ctx, http.MethodGet, "/messages?idempotency_key="+url.QueryEscape(idempotencyKey), "", nil, &out)
	return out, err
}

// Alert tells whoever listens to this level on the Alerts page of the project,
// and returns how many channels do. text is optional.
func (c *Client) Alert(ctx context.Context, level, title, text string) (int, error) {
	var out struct {
		Channels int `json:"channels"`
	}
	err := c.do(ctx, http.MethodPost, "/alerts", "", map[string]string{"level": level, "title": title, "text": text}, &out)
	return out.Channels, err
}

// Error is an answer of the server other than a success.
type Error struct {
	StatusCode int    `json:"-"`
	Name       string `json:"name"` // such as "validation_error", empty when a proxy answered
	Message    string `json:"message"`
}

func (e *Error) Error() string {
	if e.Message == "" {
		return fmt.Sprintf("shirase: unexpected answer %d %s", e.StatusCode, http.StatusText(e.StatusCode))
	}
	return "shirase: " + e.Message
}

// temporary includes the 404 of a proxy that has lost the server for a moment.
func (e *Error) temporary() bool {
	return e.StatusCode >= 500 || e.StatusCode == http.StatusTooManyRequests ||
		e.StatusCode == http.StatusNotFound && e.Name == ""
}

// do tries again while the server is unreachable or broken, for as long as ctx allows.
func (c *Client) do(ctx context.Context, method, path, key string, in, out any) error {
	var body []byte
	if in != nil {
		var err error
		if body, err = json.Marshal(in); err != nil {
			return fmt.Errorf("shirase: %w", err)
		}
	}
	wait := c.wait
	for try := 1; ; try++ {
		err := c.once(ctx, method, path, key, body, out)
		var answer *Error
		if err == nil || try == tries || ctx.Err() != nil || errors.As(err, &answer) && !answer.temporary() {
			return err
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("%w, last error: %w", ctx.Err(), err)
		case <-time.After(wait/2 + rand.N(wait)):
		}
		wait *= 2
	}
}

func (c *Client) once(ctx context.Context, method, path, key string, body []byte, out any) error {
	req, err := http.NewRequestWithContext(ctx, method, c.url+path, bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("shirase: %w", err)
	}
	req.Header.Set("Authorization", "Bearer "+c.key)
	req.Header.Set("Content-Type", "application/json")
	if key != "" {
		req.Header.Set("Idempotency-Key", key)
	}
	res, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf("shirase: %w", err)
	}
	defer func() { _ = res.Body.Close() }()
	b, err := io.ReadAll(res.Body)
	if err != nil {
		return fmt.Errorf("shirase: %w", err)
	}
	if res.StatusCode != http.StatusOK {
		e := &Error{}
		_ = json.Unmarshal(b, e) // not JSON when a proxy answers
		e.StatusCode = res.StatusCode
		return e
	}
	if err := json.Unmarshal(b, out); err != nil {
		return fmt.Errorf("shirase: the answer is not from Shirase, check the address: %w", err)
	}
	return nil
}
