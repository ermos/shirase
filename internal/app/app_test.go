package app

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/ermos/shirase/internal/fakeaws"
	"github.com/ermos/shirase/internal/store"
	"github.com/ermos/shirase/internal/storetest"
)

type client struct {
	t   *testing.T
	url string
	*http.Client
	token string
}

func (c *client) do(method, path, body string, want int) map[string]any {
	c.t.Helper()
	req, _ := http.NewRequest(method, c.url+path, strings.NewReader(body))
	if c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
		req.Header.Set("Idempotency-Key", "order-1")
	}
	res, err := c.Do(req)
	if err != nil {
		c.t.Fatal(err)
	}
	defer func() { _ = res.Body.Close() }()
	b, _ := io.ReadAll(res.Body)
	if res.StatusCode != want {
		c.t.Fatalf("%s %s: got %d, want %d: %s", method, path, res.StatusCode, want, b)
	}
	var out map[string]any
	_ = json.Unmarshal(b, &out)
	return out
}

func eventually(t *testing.T, what string, check func() bool) {
	t.Helper()
	for range 100 {
		if check() {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("timed out: %s", what)
}

// The whole path, through the real AWS SDK: set up, connect, send, receive the
// SES event, call the webhook.
func TestSetupToWebhook(t *testing.T) {
	aws := httptest.NewServer(fakeaws.New())
	defer aws.Close()
	t.Setenv("AWS_ENDPOINT_URL", aws.URL)

	st := storetest.Open(t)
	a, err := New(st, Config{})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { a.Run(ctx); close(done) }()
	defer func() { cancel(); <-done }()

	srv := httptest.NewServer(a.Handler(http.NotFoundHandler()))
	defer srv.Close()
	admin := &client{t: t, url: srv.URL, Client: srv.Client()}
	admin.do("GET", "/api/projects", "", 401)
	admin.do("POST", "/api/setup", `{"username":"kim","password":"short"}`, 422)

	jar := &cookies{}
	admin.Client = &http.Client{Transport: jar}
	admin.do("POST", "/api/setup", `{"username":"Kim","password":"open shirase please"}`, 200)
	admin.do("POST", "/api/setup", `{"username":"eve","password":"someone else here"}`, 409)
	admin.do("POST", "/api/login", `{"username":"kim","password":"someone else here"}`, 401)
	admin.do("POST", "/api/login", `{"username":"eve","password":"open shirase please"}`, 401)
	admin.do("POST", "/api/aws", `{"region":"eu-west-1","access_key_id":"k","secret_access_key":"s"}`, 200)
	project := admin.do("POST", "/api/projects", `{"name":"Toto"}`, 200)["id"].(string)
	base := "/api/projects/" + project
	admin.do("GET", "/api/projects/unknown/messages", "", 404)

	calls := make(chan *http.Request, 10)
	bodies := make(chan string, 10)
	hook := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		calls <- r
		bodies <- string(b)
	}))
	defer hook.Close()
	admin.do("POST", base+"/webhooks", `{"url":"`+hook.URL+`"}`, 200)
	hooks, _ := st.Webhooks(project)

	token := admin.do("POST", base+"/keys", `{"name":"shop"}`, 200)["token"].(string)
	api := &client{t: t, url: srv.URL, Client: srv.Client(), token: token}
	email := `{"channel":"email","to":"bounce@example.org","subject":"Hi","text":"Hello"}`
	api.do("POST", "/api/v1/messages", email, 422) // no default address yet
	admin.do("PUT", base, `{"default_from":"Toto <contact@example.com>"}`, 200)
	api.do("POST", "/api/v1/messages", email, 403) // not verified yet
	if err := st.AddSender(store.Sender{ProjectID: project, Name: "example.com", Status: "verified"}); err != nil {
		t.Fatal(err)
	}
	api.do("POST", "/api/v1/messages", strings.Replace(email, `"text"`, `"attachments"`, 1), 422)
	id := api.do("POST", "/api/v1/messages", email, 200)["id"].(string)
	if again := api.do("POST", "/api/v1/messages", email, 200)["id"]; again != id {
		t.Fatalf("same idempotency key, got a new email %v", again)
	}

	if m := api.do("GET", "/api/v1/messages?idempotency_key=order-1", "", 200); m["id"] != id || m["from"] != `"Toto" <contact@example.com>` {
		t.Fatalf("got %v", m)
	}

	eventually(t, "the bounce is recorded", func() bool {
		return api.do("GET", "/api/v1/messages/"+id, "", 200)["status"] == "bounced"
	})
	for range 2 { // sent and bounced
		select {
		case r := <-calls:
			want, _ := sign(hooks[0].Secret, r.Header.Get("Webhook-Id"), r.Header.Get("Webhook-Timestamp"), <-bodies)
			if got := r.Header.Get("Webhook-Signature"); got != want {
				t.Fatalf("signature: got %q, want %q", got, want)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("the webhook was not called")
		}
	}

	admin.do("POST", "/api/logout", "", 200)
	admin.do("GET", base+"/messages", "", 401)
}

func TestUsers(t *testing.T) {
	st := storetest.Open(t)
	a, err := New(st, Config{AdminUsername: "admin", AdminPassword: "open shirase please"})
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(a.Handler(http.NotFoundHandler()))
	defer srv.Close()
	browser := func() *client {
		return &client{t: t, url: srv.URL, Client: &http.Client{Transport: &cookies{}}}
	}
	admin, sam, laptop := browser(), browser(), browser()
	admin.do("POST", "/api/setup", `{"username":"eve","password":"someone else here"}`, 409)
	admin.do("POST", "/api/login", `{"username":"admin","password":"open shirase please"}`, 200)
	admin.do("POST", "/api/users", `{"username":"sam","password":"password of sam"}`, 200)
	admin.do("POST", "/api/users", `{"username":"SAM","password":"takes the place"}`, 422)
	admin.do("DELETE", "/api/users/admin", "", 422) // oneself

	for _, c := range []*client{sam, laptop} {
		c.do("POST", "/api/login", `{"username":"Sam","password":"password of sam"}`, 200)
	}
	sam.do("PUT", "/api/password", `{"current":"wrong","new":"another of sam"}`, 422)
	sam.do("PUT", "/api/password", `{"current":"password of sam","new":"another of sam"}`, 200)
	sam.do("GET", "/api/projects", "", 200)
	laptop.do("GET", "/api/projects", "", 401)
	laptop.do("POST", "/api/login", `{"username":"sam","password":"password of sam"}`, 401)

	admin.do("DELETE", "/api/users/sam", "", 200)
	sam.do("GET", "/api/projects", "", 401)
	if err := st.DeleteUser("admin"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("the last user is gone, anybody can set Shirase up again: %v", err)
	}

	// The way back in after a lost password.
	if _, err := New(st, Config{AdminUsername: "admin", AdminPassword: "a brand new one"}); err != nil {
		t.Fatal(err)
	}
	admin.do("GET", "/api/projects", "", 401)
	admin.do("POST", "/api/login", `{"username":"admin","password":"a brand new one"}`, 200)
}

// cookies always sends back the last cookies received.
type cookies struct{ last []*http.Cookie }

func (c *cookies) RoundTrip(r *http.Request) (*http.Response, error) {
	for _, k := range c.last {
		r.AddCookie(k)
	}
	res, err := http.DefaultTransport.RoundTrip(r)
	if err == nil && len(res.Cookies()) > 0 {
		c.last = res.Cookies()
	}
	return res, err
}

// Vector from the Standard Webhooks specification.
func TestSign(t *testing.T) {
	got, err := sign("whsec_MfKQ9r8GKYqrTwjUPD8ILPZIo2LaLaSw", "msg_p5jXN8AQM9LWM0D4loKWxJek", "1614265330", `{"test": 2432232314}`)
	if want := "v1,g0hM9SsE+OTPJTGt/tmIKtSyZlE3uFJELVlNIOLJ1OE="; err != nil || got != want {
		t.Fatalf("got %q, want %q (%v)", got, want, err)
	}
}

// flakyBrick fails until it is told not to.
type flakyBrick struct {
	err error
}

func (*flakyBrick) check(*store.Message) error { return nil }
func (*flakyBrick) rate() float64              { return 1000 }
func (b *flakyBrick) send(context.Context, store.Message) (string, error) {
	return "provider-1", b.err
}

func TestOutcomes(t *testing.T) {
	st := storetest.Open(t)
	a := &App{store: st}
	project, err := st.CreateProject("toto")
	if err != nil {
		t.Fatal(err)
	}
	attempt := func(ttl time.Duration, sendErr error) store.Message {
		t.Helper()
		id, err := st.Enqueue(store.Message{ProjectID: project, Channel: "sms", ExpiresAt: time.Now().Add(ttl)})
		if err != nil {
			t.Fatal(err)
		}
		m, err := st.Claim("sms", lease)
		if err != nil || m.ID != id {
			t.Fatalf("claimed %q: %v", m.ID, err)
		}
		if err := a.send(context.Background(), &flakyBrick{sendErr}, m); err != nil {
			t.Fatal(err)
		}
		m, _, _ = st.Message(project, id, "")
		return m
	}
	outage := errors.New("the provider is down")
	if m := attempt(time.Hour, nil); m.Status != "sent" || m.ProviderID != "provider-1" {
		t.Errorf("success: %+v", m)
	}
	if m := attempt(time.Hour, outage); m.Status != "queued" || m.Error == "" || time.Until(m.NextAttemptAt) < 20*time.Second {
		t.Errorf("an outage must be tried again later: %+v", m)
	}
	if m := attempt(10*time.Second, outage); m.Status != "failed" {
		t.Errorf("no time left to try again: %+v", m)
	}
	if m := attempt(-time.Second, nil); m.Status != "failed" || m.ProviderID != "" {
		t.Errorf("an expired message must not go out: %+v", m)
	}
	m := attempt(time.Hour, permanent("wrong number"))
	if m.Status != "failed" {
		t.Errorf("a refusal is final: %+v", m)
	}

	if n, err := st.RetryFailed(project, m.ID, defaultTTL); err != nil || n != 1 {
		t.Fatalf("queued %d again: %v", n, err)
	}
	m, err = st.Claim("sms", lease)
	if err != nil {
		t.Fatal(err)
	}
	if err := a.send(context.Background(), &flakyBrick{}, m); err != nil {
		t.Fatal(err)
	}
	if m, _, _ := st.Message(project, m.ID, ""); m.Status != "sent" || m.Error != "" {
		t.Errorf("after a manual retry: %+v", m)
	}
}
