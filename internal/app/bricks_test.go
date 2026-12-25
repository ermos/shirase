package app

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"

	webpush "github.com/SherClockHolmes/webpush-go"

	"github.com/ermos/shirase/internal/store"
	"github.com/ermos/shirase/internal/storetest"
)

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func answer(status int, body string) *http.Response {
	return &http.Response{StatusCode: status, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body))}
}

func isPermanent(err error) bool {
	var p permanentError
	return errors.As(err, &p)
}

func TestHookBrick(t *testing.T) {
	st := storetest.Open(t)
	project, err := st.CreateProject("toto")
	if err != nil {
		t.Fatal(err)
	}
	b := discordBrick(st)
	const address = "https://discord.com/api/webhooks/1/secret"
	if err := st.SaveDestination(project, "discord", "ops", address); err != nil {
		t.Fatal(err)
	}
	m := store.Message{ProjectID: project, Channel: "discord", To: store.List{"#ops"}, Text: "Deployed"}
	if err := b.check(&m); err != nil {
		t.Fatal(err)
	}
	if err := b.check(&store.Message{ProjectID: project, Channel: "discord", To: store.List{"ops"}, Text: "x", HTML: "<p>x</p>"}); err == nil {
		t.Error("html must be refused, not ignored")
	}

	respond := func(status int, body string) {
		b.client.Transport = roundTrip(func(r *http.Request) (*http.Response, error) {
			sent, _ := io.ReadAll(r.Body)
			if r.URL.String() != address+"?wait=true" || string(sent) != `{"content":"Deployed"}` {
				t.Errorf("called %s with %s", r.URL, sent)
			}
			return answer(status, body), nil
		})
	}
	respond(200, `{"id":"42"}`)
	if id, err := b.send(context.Background(), m); err != nil || id != "42" {
		t.Errorf("got %q, %v", id, err)
	}
	for status, want := range map[int]bool{404: true, 429: false, 503: false} {
		respond(status, "no")
		if _, err := b.send(context.Background(), m); err == nil || isPermanent(err) != want {
			t.Errorf("%d: got %v, want permanent %v", status, err, want)
		}
	}

	b.client.Transport = roundTrip(func(*http.Request) (*http.Response, error) { return nil, errors.New("no route") })
	if _, err := b.send(context.Background(), m); err == nil || strings.Contains(err.Error(), "secret") {
		t.Errorf("the address leaks: %v", err)
	}
}

func TestHookAddresses(t *testing.T) {
	slack, discord := slackBrick(nil).address, discordBrick(nil).address
	if !slack.MatchString("https://hooks.slack.com/services/T0/B0/abc") || !discord.MatchString("https://discord.com/api/webhooks/1/a-b_c") {
		t.Error("a real address is refused")
	}
	for _, address := range []string{
		"https://hooks.slack.com.evil.com/services/T0", "https://hooks.slack.com@evil.com/x", "http://hooks.slack.com/services/T0",
		"https://discord.com.evil.com/api/webhooks/1/a", "https://discord.com/api/webhooks/1/../../users",
	} {
		if slack.MatchString(address) || discord.MatchString(address) {
			t.Errorf("%s is accepted", address)
		}
	}
}

func TestPushBrick(t *testing.T) {
	st := storetest.Open(t)
	project, err := st.CreateProject("toto")
	if err != nil {
		t.Fatal(err)
	}
	b, err := newPushBrick(st)
	if err != nil {
		t.Fatal(err)
	}
	if again, err := newPushBrick(st); err != nil || again.PublicKey != b.PublicKey {
		t.Fatalf("the keys changed at restart: %v", err)
	}
	_, browserKey, _ := webpush.GenerateVAPIDKeys() // any P-256 key will do
	subscribe := func(endpoint string) {
		t.Helper()
		s := store.Subscription{Endpoint: endpoint, P256dh: browserKey, Auth: "AAAAAAAAAAAAAAAAAAAAAA"}
		if err := errors.Join(checkSubscription(s), st.SaveSubscription(project, "user-42", s)); err != nil {
			t.Fatal(err)
		}
	}
	m := store.Message{ProjectID: project, Channel: "push", To: store.List{"user-42"}, Subject: "Hi", Text: "There"}
	if err := b.check(&m); err == nil {
		t.Error("nobody is subscribed yet")
	}

	subscribe("https://127.0.0.1:1/x")
	if _, err := b.send(context.Background(), m); err == nil || !strings.Contains(err.Error(), "not a public address") {
		t.Fatalf("a private address was called: %v", err)
	}
	if err := st.DeleteSubscription("https://127.0.0.1:1/x"); err != nil {
		t.Fatal(err)
	}

	subscribe("https://push.example.com/gone")
	subscribe("https://push.example.com/live")
	b.client.Transport = roundTrip(func(r *http.Request) (*http.Response, error) {
		if body, _ := io.ReadAll(r.Body); strings.Contains(string(body), "There") {
			t.Error("the notification is not encrypted")
		}
		if strings.HasSuffix(r.URL.Path, "gone") {
			return answer(410, ""), nil
		}
		return answer(201, ""), nil
	})
	if _, err := b.send(context.Background(), m); err != nil {
		t.Fatal(err)
	}
	if subs, _ := st.Subscriptions(project, "user-42"); len(subs) != 1 {
		t.Errorf("got %d subscriptions, want only the live one", len(subs))
	}
}
