package app

import (
	"bytes"
	"context"
	"crypto/ecdh"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/mail"
	"net/netip"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"time"
	"unicode/utf8"

	webpush "github.com/SherClockHolmes/webpush-go"

	"github.com/ermos/shirase/internal/store"
)

// brick sends messages on one channel. To add one: implement this, register it
// in New, and give it a page in web/src/Bricks.tsx.
type brick interface {
	// check validates a message before it is queued, and may normalise it.
	check(m *store.Message) error
	// send returns the id given by the provider, if any. Errors are tried again
	// later, unless they are a permanentError.
	send(ctx context.Context, m store.Message) (string, error)
	// rate is the number of messages per second the provider accepts.
	rate() float64
}

// permanentError means that trying again would fail the same way.
type permanentError struct{ error }

func permanent(format string, args ...any) error {
	return permanentError{fmt.Errorf(format, args...)}
}

// checkFields refuses fields that the channel would ignore, and enforces the
// single recipient and the text that every channel but email has.
func checkFields(m *store.Message, maxText int, optional ...string) error {
	for _, f := range []struct {
		name string
		used bool
	}{
		{"from", m.From != ""}, {"cc", len(m.Cc) > 0}, {"bcc", len(m.Bcc) > 0}, {"reply_to", len(m.ReplyTo) > 0},
		{"subject", m.Subject != ""}, {"html", m.HTML != ""}, {"url", m.URL != ""},
	} {
		if f.used && !slices.Contains(optional, f.name) {
			return invalid("%q does not exist on the %s channel.", f.name, m.Channel)
		}
	}
	if len(m.To) != 1 || m.To[0] == "" {
		return invalid(`"to" must be a single recipient on the %s channel.`, m.Channel)
	}
	if strings.TrimSpace(m.Text) == "" {
		return invalid(`"text" is missing.`)
	}
	if n := utf8.RuneCountInString(m.Text); n > maxText {
		return invalid("The text has %d characters. The %s channel takes %d at most.", n, m.Channel, maxText)
	}
	return nil
}

// Email, through Amazon SES

const maxRecipients = 50 // SES limit per email

type emailBrick struct{ app *App }

func (b emailBrick) rate() float64 { return b.app.rate() }

func (b emailBrick) check(m *store.Message) error {
	if _, err := b.app.client(); err != nil {
		return err
	}
	if m.From == "" {
		p, err := b.app.store.Project(m.ProjectID)
		if err != nil {
			return err
		}
		if p.DefaultFrom == "" {
			return invalid(`"from" is missing, and the project has no default address.`)
		}
		m.From = p.DefaultFrom
	}
	from, err := mail.ParseAddress(m.From)
	if err != nil {
		return invalid(`"from" must be an address, such as you@example.com or Name <you@example.com>.`)
	}
	switch {
	case m.URL != "":
		return invalid(`"url" does not exist on the email channel.`)
	case len(m.To) == 0:
		return invalid(`"to" is missing.`)
	case len(m.To)+len(m.Cc)+len(m.Bcc) > maxRecipients:
		return invalid("An email has at most %d recipients.", maxRecipients)
	case strings.TrimSpace(m.Subject) == "":
		return invalid(`"subject" is missing.`)
	case strings.ContainsAny(m.Subject, "\r\n"):
		return invalid(`"subject" must be a single line.`)
	case m.HTML == "" && m.Text == "":
		return invalid(`Give "html", "text" or both.`)
	}
	for _, list := range []store.List{m.To, m.Cc, m.Bcc, m.ReplyTo} {
		for i, address := range list {
			parsed, err := mail.ParseAddress(address)
			if err != nil {
				return invalid("%q is not an email address.", address)
			}
			list[i] = formatAddress(parsed)
		}
	}
	m.From = formatAddress(from)
	ok, err := b.app.store.CanSendFrom(m.ProjectID, from.Address)
	if err != nil {
		return err
	}
	if !ok {
		return &httpError{http.StatusForbidden, "sender_not_verified",
			from.Address + " is not a verified sender of this project. Add it, or its domain."}
	}
	return nil
}

// formatAddress encodes names with accents, and leaves bare addresses bare.
func formatAddress(a *mail.Address) string {
	if a.Name == "" {
		return a.Address
	}
	return a.String()
}

func (b emailBrick) send(ctx context.Context, m store.Message) (string, error) {
	c, err := b.app.client()
	if err != nil {
		return "", err
	}
	return c.SendEmail(ctx, m)
}

// SMS, through Amazon SNS

var (
	phonePattern    = regexp.MustCompile(`^\+[1-9]\d{6,14}$`)
	senderIDPattern = regexp.MustCompile(`^[A-Za-z0-9]{1,11}$`)
	hasLetter       = regexp.MustCompile(`[A-Za-z]`)
)

type smsBrick struct{ app *App }

func (smsBrick) rate() float64 { return 10 }

func (b smsBrick) check(m *store.Message) error {
	if _, err := b.app.client(); err != nil {
		return err
	}
	if err := checkFields(m, 1600, "from"); err != nil {
		return err
	}
	if err := checkPhone(m); err != nil {
		return err
	}
	if m.From != "" && (!senderIDPattern.MatchString(m.From) || !hasLetter.MatchString(m.From)) {
		return invalid(`"from" must be a name of at most 11 letters and digits.`)
	}
	return nil
}

func checkPhone(m *store.Message) error {
	m.To[0] = strings.NewReplacer(" ", "", ".", "", "-", "", "(", "", ")", "").Replace(m.To[0])
	if !phonePattern.MatchString(m.To[0]) {
		return invalid(`"to" must be a phone number with its country code, such as +33612345678.`)
	}
	return nil
}

func (b smsBrick) send(ctx context.Context, m store.Message) (string, error) {
	c, err := b.app.client()
	if err != nil {
		return "", err
	}
	return c.SendSMS(ctx, m)
}

// Slack and Discord, through the webhook address each gives for a channel

type hookBrick struct {
	store          *store.Store
	client         *http.Client
	channel, label string
	address        *regexp.Regexp // also keeps us from calling anything else
	example        string
	perSecond      float64
	maxText        int
	field          string // that holds the text
	query          string
}

func newHookClient() *http.Client {
	return &http.Client{Timeout: 10 * time.Second, CheckRedirect: noRedirect}
}

func noRedirect(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }

func slackBrick(st *store.Store) hookBrick {
	return hookBrick{
		store: st, client: newHookClient(), channel: "slack", label: "Slack",
		address: regexp.MustCompile(`^https://hooks\.slack\.com/[A-Za-z0-9/_-]+$`),
		example: "https://hooks.slack.com/services/...", perSecond: 1, maxText: 40000, field: "text",
	}
}

func discordBrick(st *store.Store) hookBrick {
	return hookBrick{
		store: st, client: newHookClient(), channel: "discord", label: "Discord",
		address: regexp.MustCompile(`^https://((ptb|canary)\.)?discord(app)?\.com/api/webhooks/[0-9]+/[A-Za-z0-9_-]+$`),
		example: "https://discord.com/api/webhooks/...", perSecond: 2, maxText: 2000, field: "content",
		query: "?wait=true", // or Discord does not say when it refuses a message
	}
}

func (b hookBrick) rate() float64 { return b.perSecond }

func (b hookBrick) check(m *store.Message) error {
	if err := checkFields(m, b.maxText); err != nil {
		return err
	}
	m.To[0] = strings.TrimPrefix(m.To[0], "#")
	_, err := b.store.DestinationURL(m.ProjectID, b.channel, m.To[0])
	if errors.Is(err, store.ErrNotFound) {
		return invalid("%q is not one of your %s channels. Add it to the brick first.", m.To[0], b.label)
	}
	return err
}

func (b hookBrick) send(ctx context.Context, m store.Message) (string, error) {
	address, err := b.store.DestinationURL(m.ProjectID, b.channel, m.To[0])
	if errors.Is(err, store.ErrNotFound) {
		return "", permanent("%q was removed from your %s channels.", m.To[0], b.label)
	}
	if err != nil {
		return "", err
	}
	body, err := json.Marshal(map[string]string{b.field: m.Text})
	if err != nil {
		return "", err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, address+b.query, bytes.NewReader(body))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	res, err := b.client.Do(req)
	if err != nil {
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err // the full error shows the address, which is a secret
		}
		return "", fmt.Errorf("%s does not answer: %w", b.label, err)
	}
	answer := readAnswer(res)
	if err := statusError(b.label, res.StatusCode, answer); err != nil {
		return "", err
	}
	var created struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal([]byte(answer), &created) // Slack answers "ok", without an id
	return created.ID, nil
}

func readAnswer(res *http.Response) string {
	defer func() { _ = res.Body.Close() }()
	b, _ := io.ReadAll(io.LimitReader(res.Body, 64<<10)) // only used to explain
	return strings.TrimSpace(string(b))
}

// statusError is nil for a success. Being too fast or a failure of the provider
// is worth another try, any other refusal is not.
func statusError(who string, status int, answer string) error {
	if status/100 == 2 {
		return nil
	}
	if len(answer) > 300 {
		answer = answer[:300]
	}
	err := fmt.Errorf("%s answered %d: %s", who, status, strings.ToValidUTF8(answer, ""))
	if status == http.StatusTooManyRequests || status >= 500 {
		return err
	}
	return permanentError{err}
}

// Browser push, through the push service of each browser

type pushBrick struct {
	store  *store.Store
	client *http.Client
	Keys   `json:"-"`
}

// Keys identify this Shirase to the push services. Changing them would lose
// every subscriber.
type Keys struct {
	PublicKey  string `json:"public_key"`
	PrivateKey string `json:"private_key"` //nolint:gosec // only goes to our database
}

func newPushBrick(st *store.Store) (*pushBrick, error) {
	b := &pushBrick{store: st, client: publicClient()}
	saved, err := st.Setting("push")
	if err != nil {
		return nil, err
	}
	if saved == "" {
		private, public, err := webpush.GenerateVAPIDKeys()
		if err != nil {
			return nil, err
		}
		keys, err := json.Marshal(Keys{public, private}) //nolint:gosec // goes to our database
		if err != nil {
			return nil, err
		}
		if _, err := st.InitSetting("push", string(keys)); err != nil {
			return nil, err
		}
		// Read back: another instance may have been first.
		if saved, err = st.Setting("push"); err != nil {
			return nil, err
		}
	}
	return b, json.Unmarshal([]byte(saved), &b.Keys)
}

var sharedAddresses = netip.MustParsePrefix("100.64.0.0/10")

// publicClient refuses private addresses. Subscriptions come from the browsers of
// strangers, who could otherwise have us call the inside of the network.
func publicClient() *http.Client {
	dialer := &net.Dialer{Timeout: 10 * time.Second, Control: func(_, address string, _ syscall.RawConn) error {
		ap, err := netip.ParseAddrPort(address)
		if err != nil {
			return err
		}
		ip := ap.Addr().Unmap()
		if !ip.IsGlobalUnicast() || ip.IsPrivate() || sharedAddresses.Contains(ip) {
			return permanent("%s is not a public address", ip)
		}
		return nil
	}}
	return &http.Client{
		Timeout: 10 * time.Second, CheckRedirect: noRedirect,
		Transport: &http.Transport{DialContext: dialer.DialContext, ForceAttemptHTTP2: true, IdleConnTimeout: time.Minute},
	}
}

func checkSubscription(s store.Subscription) error {
	u, err := url.Parse(s.Endpoint)
	if err != nil || u.Scheme != "https" || u.Host == "" || len(s.Endpoint) > 2048 {
		return invalid(`"subscription.endpoint" must be the https address given by the browser.`)
	}
	key, err := decodeKey(s.P256dh)
	if err == nil {
		_, err = ecdh.P256().NewPublicKey(key)
	}
	if err != nil {
		return invalid(`"subscription.keys.p256dh" is not valid.`)
	}
	if auth, err := decodeKey(s.Auth); err != nil || len(auth) != 16 {
		return invalid(`"subscription.keys.auth" is not valid.`)
	}
	return nil
}

func decodeKey(s string) ([]byte, error) {
	return base64.RawURLEncoding.DecodeString(strings.TrimRight(s, "="))
}

func (*pushBrick) rate() float64 { return 20 }

func (b *pushBrick) check(m *store.Message) error {
	if err := checkFields(m, 1000, "subject", "url"); err != nil {
		return err
	}
	if strings.TrimSpace(m.Subject) == "" {
		return invalid(`"subject" is missing. It is the title of the notification.`)
	}
	if m.URL != "" {
		if u, err := url.Parse(m.URL); err != nil || u.Host == "" || (u.Scheme != "https" && u.Scheme != "http") {
			return invalid(`"url" must be a full address, such as https://example.com/orders/1.`)
		}
	}
	if payload, err := pushPayload(*m); err != nil {
		return err
	} else if len(payload) > 3000 { // push services stop at 4096 once encrypted
		return invalid("The notification is too long. Shorten its subject, text or url.")
	}
	subs, err := b.store.Subscriptions(m.ProjectID, m.To[0])
	if err != nil {
		return err
	}
	if len(subs) == 0 {
		return invalid("%q has no browser subscribed.", m.To[0])
	}
	return nil
}

func pushPayload(m store.Message) ([]byte, error) {
	return json.Marshal(map[string]string{"title": m.Subject, "body": m.Text, "url": m.URL})
}

// send reaches every browser of the person, and succeeds if one accepts.
func (b *pushBrick) send(ctx context.Context, m store.Message) (string, error) {
	subs, err := b.store.Subscriptions(m.ProjectID, m.To[0])
	if err != nil {
		return "", err
	}
	payload, err := pushPayload(m)
	if err != nil {
		return "", err
	}
	failure, accepted := permanent("%q has no browser subscribed any more.", m.To[0]), false
	for _, s := range subs {
		res, err := webpush.SendNotificationWithContext(ctx, payload,
			&webpush.Subscription{Endpoint: s.Endpoint, Keys: webpush.Keys{P256dh: s.P256dh, Auth: s.Auth}},
			&webpush.Options{
				HTTPClient: b.client, TTL: 24 * 60 * 60, Subscriber: "https://github.com/ermos/shirase",
				VAPIDPublicKey: b.PublicKey, VAPIDPrivateKey: b.PrivateKey,
			})
		if err != nil {
			failure = err
			continue
		}
		answer := readAnswer(res)
		if res.StatusCode == http.StatusNotFound || res.StatusCode == http.StatusGone {
			if err := b.store.DeleteSubscription(s.Endpoint); err != nil {
				return "", err
			}
			continue
		}
		if err := statusError("The push service", res.StatusCode, answer); err != nil {
			failure = err
			continue
		}
		accepted = true
	}
	if accepted {
		return "", nil
	}
	return "", failure
}
