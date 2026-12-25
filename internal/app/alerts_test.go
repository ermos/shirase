package app

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/ermos/shirase/internal/store"
	"github.com/ermos/shirase/internal/storetest"
)

func TestAlerts(t *testing.T) {
	defer func(d time.Duration) { store.BurstDelay = d }(store.BurstDelay)
	store.BurstDelay = 0
	st := storetest.Open(t)
	a, err := New(st, Config{})
	if err != nil {
		t.Fatal(err)
	}
	project, err := st.CreateProject("Toto")
	if err != nil {
		t.Fatal(err)
	}
	for name, level := range map[string]string{"all": "info", "urgent": "error"} {
		if err := errors.Join(
			st.SaveDestination(project, "slack", name, "https://hooks.slack.com/services/"+name),
			st.SaveAlertChannel(project, store.AlertChannel{Channel: "slack", To: name, Level: level}),
		); err != nil {
			t.Fatal(err)
		}
	}
	// told runs the alert loop until it is idle, and returns who was told what.
	told := func() map[string]string {
		t.Helper()
		for err := error(nil); !errors.Is(err, store.ErrNotFound); {
			if err = a.tellNextAlert(); err != nil && !errors.Is(err, store.ErrNotFound) {
				t.Fatal(err)
			}
		}
		out := map[string]string{}
		for {
			m, err := st.Claim("slack", lease)
			if errors.Is(err, store.ErrNotFound) {
				return out
			}
			if err != nil {
				t.Fatal(err)
			}
			out[m.To[0]] += m.Text
			// Alerts that fail must not raise alerts.
			if err := a.send(context.Background(), &flakyBrick{permanent("no")}, m); err != nil {
				t.Fatal(err)
			}
		}
	}
	fail := func(n int) {
		t.Helper()
		for range n {
			if _, err := st.Enqueue(store.Message{ProjectID: project, Channel: "sms", To: store.List{"+33600000000"}, ExpiresAt: time.Now().Add(time.Hour)}); err != nil {
				t.Fatal(err)
			}
			m, err := st.Claim("sms", lease)
			if err != nil {
				t.Fatal(err)
			}
			if err := a.send(context.Background(), &flakyBrick{permanent("wrong <number>")}, m); err != nil {
				t.Fatal(err)
			}
		}
	}

	fail(3)
	got := told()
	if len(got) != 2 || !strings.Contains(got["urgent"], "Error in Toto: 3 SMS failed") || !strings.Contains(got["all"], "wrong &lt;number&gt;") {
		t.Fatalf("got %q", got)
	}
	fail(2)
	if got := told(); len(got) != 0 {
		t.Errorf("told again during the quiet time: %q", got)
	}
	if err := st.RaiseAlert(project, "warn", "Stock is low", "2 left"); err != nil {
		t.Fatal(err)
	}
	if got := told(); len(got) != 1 || !strings.Contains(got["all"], "Warning in Toto: Stock is low\n2 left") {
		t.Errorf("got %q", got)
	}
	channels, err := st.AlertChannels(project)
	if err != nil || channels[0].LastError == "" {
		t.Errorf("a broken alert channel must show: %+v, %v", channels, err)
	}
}

func TestWhatsAppBrick(t *testing.T) {
	st := storetest.Open(t)
	project, err := st.CreateProject("toto")
	if err != nil {
		t.Fatal(err)
	}
	b := whatsAppBrick{st, newHookClient()}
	m := store.Message{ProjectID: project, Channel: "whatsapp", To: store.List{"+33 6 12 34 56 78"}, Text: "Two\nlines"}
	if err := b.check(&m); err == nil {
		t.Error("the brick is not connected yet")
	}
	if err := st.SaveWhatsApp(project, store.WhatsApp{PhoneID: "12345", Token: "token", Template: "shirase", Language: "en"}); err != nil {
		t.Fatal(err)
	}
	if err := b.check(&m); err != nil {
		t.Fatal(err)
	}
	respond := func(status int, body string) {
		b.client.Transport = roundTrip(func(r *http.Request) (*http.Response, error) {
			sent, _ := io.ReadAll(r.Body)
			if r.URL.Path != "/v25.0/12345/messages" || r.Header.Get("Authorization") != "Bearer token" ||
				!strings.Contains(string(sent), `"to":"+33612345678"`) || !strings.Contains(string(sent), `"text":"Two lines"`) {
				t.Errorf("called %s with %s", r.URL, sent)
			}
			return answer(status, body), nil
		})
	}
	respond(200, `{"messages":[{"id":"wamid.1"}]}`)
	if id, err := b.send(context.Background(), m); err != nil || id != "wamid.1" {
		t.Errorf("got %q, %v", id, err)
	}
	for body, want := range map[string]bool{
		`{"error":{"code":130429,"message":"Rate limit hit"}}`:          false,
		`{"error":{"code":132001,"message":"Template does not exist"}}`: true,
	} {
		respond(400, body)
		if _, err := b.send(context.Background(), m); err == nil || isPermanent(err) != want {
			t.Errorf("%s: got %v, want permanent %v", body, err, want)
		}
	}
}
