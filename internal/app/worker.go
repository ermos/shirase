package app

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/ermos/shirase/internal/aws"
	"github.com/ermos/shirase/internal/store"
)

const (
	defaultTTL = 24 * time.Hour  // how long a message or a webhook call is tried
	lease      = 2 * time.Minute // must outlast a send and the saving of its result
)

// backoff is 30s, 1m, 2m... up to an hour, which covers any usual outage.
func backoff(attempt int) time.Duration {
	return min(30*time.Second<<min(attempt-1, 7), time.Hour)
}

func sleep(ctx context.Context, d time.Duration) {
	select {
	case <-ctx.Done():
	case <-time.After(d):
	}
}

// Run does all the background work until ctx is done.
func (a *App) Run(ctx context.Context) {
	var wg sync.WaitGroup
	for _, loop := range []func(context.Context){a.eventLoop, a.senderLoop, a.webhookLoop, a.alertLoop, a.hourlyLoop} {
		wg.Go(func() { loop(ctx) })
	}
	for channel, b := range a.bricks {
		wg.Go(func() { a.sendLoop(ctx, channel, b) })
	}
	wg.Wait()
}

func (a *App) sendLoop(ctx context.Context, channel string, b brick) {
	var wg sync.WaitGroup
	defer wg.Wait()
	slots := make(chan struct{}, 20)
	for ctx.Err() == nil {
		slots <- struct{}{}
		m, err := a.store.Claim(channel, lease)
		if err != nil {
			<-slots
			if !errors.Is(err, store.ErrNotFound) {
				log.Printf("read the %s queue: %v", channel, err)
			}
			select {
			case <-ctx.Done():
			case <-a.wake[channel]:
			case <-time.After(time.Second):
			}
			continue
		}
		wg.Go(func() {
			defer func() { <-slots }()
			// A shutdown lets the messages already claimed go out.
			sendCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
			defer cancel()
			if err := a.send(sendCtx, b, m); err != nil {
				log.Printf("message %s: %v", m.ID, err)
			}
		})
		sleep(ctx, time.Duration(float64(time.Second)/b.rate()))
	}
}

func (a *App) send(ctx context.Context, b brick, m store.Message) error {
	fail := func(reason string) error {
		return a.store.AddEvent(newEvent(m.ID, "failed", map[string]string{"error": reason}), reason, "", defaultTTL)
	}
	if time.Now().After(m.ExpiresAt) { // Shirase was down, and the message is now too old
		return fail("Expired before it could be sent. " + m.Error)
	}
	started := time.Now() // so that "sent" always comes before "delivered"
	providerID, err := b.send(ctx, m)
	if err == nil {
		sent := newEvent(m.ID, "sent", map[string]string{"provider_id": providerID})
		sent.CreatedAt = started
		// Insist: if this is not saved, the message goes out again after its lease.
		for try := 1; ; try++ {
			err := a.store.AddEvent(sent, "", providerID, defaultTTL)
			if err == nil || try == 20 {
				return err
			}
			time.Sleep(3 * time.Second)
		}
	}
	reason := aws.Explain(err)
	var final permanentError
	wait := backoff(m.Attempts)
	if errors.As(err, &final) || aws.Permanent(err) || time.Now().Add(wait).After(m.ExpiresAt) {
		return fail(reason)
	}
	return a.store.RetryLater(m, reason, wait)
}

func newEvent(messageID, kind string, details map[string]string) store.Event {
	b, _ := json.Marshal(details) // a map of strings always encodes
	return store.Event{ID: rand.Text(), MessageID: messageID, Type: kind, Details: b, CreatedAt: time.Now()}
}

func (a *App) eventLoop(ctx context.Context) {
	for ctx.Err() == nil {
		c := a.aws.Load()
		if c == nil {
			sleep(ctx, time.Second)
			continue
		}
		if err := c.Receive(ctx, func(ev store.Event, reason string) error {
			return a.store.AddEvent(ev, reason, "", defaultTTL)
		}); err != nil && ctx.Err() == nil {
			log.Printf("read SES events: %v", err)
			sleep(ctx, 10*time.Second)
		}
	}
}

// senderLoop notices when the DNS records of a domain are found, and when
// another instance changed the AWS connection.
func (a *App) senderLoop(ctx context.Context) {
	for ctx.Err() == nil {
		if err := a.loadAWS(ctx); err != nil && ctx.Err() == nil {
			log.Printf("read the AWS connection: %v", err)
		}
		if c := a.aws.Load(); c != nil {
			names, err := a.store.PendingSenders()
			if err != nil {
				log.Printf("list senders: %v", err)
			}
			for _, name := range names {
				if _, err := a.refreshSender(ctx, c, name); err != nil && ctx.Err() == nil {
					log.Printf("check sender %s: %v", name, err)
				}
			}
		}
		sleep(ctx, 15*time.Second)
	}
}

func (a *App) refreshSender(ctx context.Context, c *aws.Client, name string) (store.Sender, error) {
	s, err := c.Sender(ctx, name)
	if err != nil {
		return s, err
	}
	return s, a.store.UpdateSender(s)
}

func (a *App) hourlyLoop(ctx context.Context) {
	for ctx.Err() == nil {
		if a.cfg.RetentionDays > 0 {
			if err := a.store.Purge(time.Now().AddDate(0, 0, -a.cfg.RetentionDays)); err != nil {
				log.Printf("delete old messages: %v", err)
			}
		}
		if err := a.store.PurgeSessions(); err != nil {
			log.Printf("delete old sessions: %v", err)
		}
		if err := a.store.PurgeAlerts(); err != nil {
			log.Printf("delete old alerts: %v", err)
		}
		if c := a.aws.Load(); c != nil {
			if account, err := c.Account(ctx); err == nil {
				a.setRate(account.Rate)
			} else if ctx.Err() == nil {
				log.Printf("read the SES quota: %v", err)
			}
		}
		sleep(ctx, time.Hour)
	}
}

var webhookClient = &http.Client{Timeout: 10 * time.Second}

// ponytail: a slow endpoint delays the calls to the others, one loop per endpoint if it hurts
func (a *App) webhookLoop(ctx context.Context) {
	for ctx.Err() == nil {
		due, err := a.store.ClaimDeliveries(20, lease)
		if err != nil {
			log.Printf("read webhook calls: %v", err)
		}
		var wg sync.WaitGroup
		for _, d := range due {
			wg.Go(func() {
				err := callWebhook(ctx, d)
				switch {
				case ctx.Err() != nil:
					return // tried again after the lease
				case err == nil:
					err = a.store.DeliveryDone(d)
				case time.Now().Add(backoff(d.Attempts)).After(d.ExpiresAt):
					err = a.store.DeliveryFailed(d, err.Error(), 0)
				default:
					err = a.store.DeliveryFailed(d, err.Error(), backoff(d.Attempts))
				}
				if err != nil {
					log.Printf("save webhook call: %v", err)
				}
			})
		}
		wg.Wait()
		if len(due) == 0 {
			sleep(ctx, time.Second)
		}
	}
}

// callWebhook signs the call as described on standardwebhooks.com, so receivers
// can check it with an existing library.
func callWebhook(ctx context.Context, d store.Delivery) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, d.URL, bytes.NewBufferString(d.Payload))
	if err != nil {
		return err
	}
	signature, timestamp := "", strconv.FormatInt(time.Now().Unix(), 10)
	if signature, err = sign(d.Secret, d.ID, timestamp, d.Payload); err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Webhook-Id", d.ID)
	req.Header.Set("Webhook-Timestamp", timestamp)
	req.Header.Set("Webhook-Signature", signature)
	res, err := webhookClient.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = res.Body.Close() }()
	_, _ = io.Copy(io.Discard, io.LimitReader(res.Body, 64<<10)) // lets the connection be reused
	if res.StatusCode/100 != 2 {
		return fmt.Errorf("the endpoint answered %s", res.Status)
	}
	return nil
}

func sign(secret, id, timestamp, payload string) (string, error) {
	key, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(secret, "whsec_"))
	if err != nil {
		return "", err
	}
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte(id + "." + timestamp + "." + payload))
	return "v1," + base64.StdEncoding.EncodeToString(mac.Sum(nil)), nil
}
