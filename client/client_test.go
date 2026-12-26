package shirase

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// serve answers each request with the next of answers, and records them.
func serve(t *testing.T, answers ...func(http.ResponseWriter)) (*Client, *[]string, *[]string) {
	t.Helper()
	var keys, bodies []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		keys, bodies = append(keys, r.Header.Get("Idempotency-Key")), append(bodies, string(b))
		answers[min(len(keys), len(answers))-1](w)
	}))
	t.Cleanup(srv.Close)
	c, err := New(srv.URL+"/", " key\n")
	if err != nil {
		t.Fatal(err)
	}
	c.wait = time.Millisecond
	return c, &keys, &bodies
}

func answer(status int, body string) func(http.ResponseWriter) {
	return func(w http.ResponseWriter) {
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	}
}

func cut(http.ResponseWriter) { panic(http.ErrAbortHandler) }

func TestSendTriesAgainWithTheSameKey(t *testing.T) {
	c, keys, bodies := serve(t, cut, answer(502, "bad gateway"), answer(404, "404 page not found"), answer(200, `{"id":"m1"}`))
	id, err := c.Send(context.Background(), Message{Channel: SMS, To: []string{"+33612345678"}, Text: "Code 1234", ExpiresIn: 5 * time.Minute})
	if err != nil || id != "m1" {
		t.Fatalf("got %q, %v", id, err)
	}
	if len(*keys) != 4 {
		t.Fatalf("got %d tries, want 4", len(*keys))
	}
	for _, k := range *keys {
		if k == "" || k != (*keys)[0] {
			t.Fatalf("the key changed between tries: %q", *keys)
		}
	}
	if want := `{"channel":"sms","to":["+33612345678"],"text":"Code 1234","expires_in":300}`; (*bodies)[3] != want {
		t.Errorf("got  %s\nwant %s", (*bodies)[3], want)
	}
}

func TestRefusalIsNotTriedAgain(t *testing.T) {
	c, keys, _ := serve(t, answer(422, `{"statusCode":422,"name":"validation_error","message":"\"text\" is missing."}`))
	_, err := c.Send(context.Background(), Message{Channel: Slack, To: []string{"ops"}, IdempotencyKey: "deploy-1"})
	var e *Error
	if !errors.As(err, &e) || e.StatusCode != 422 || e.Name != "validation_error" {
		t.Fatalf("got %v", err)
	}
	if len(*keys) != 1 || (*keys)[0] != "deploy-1" {
		t.Errorf("got tries with keys %q", *keys)
	}
}

func TestContextStopsTheTries(t *testing.T) {
	c, _, _ := serve(t, answer(503, ""))
	c.wait = time.Hour
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	_, err := c.Get(ctx, "m1")
	var e *Error
	if !errors.Is(err, context.DeadlineExceeded) || !errors.As(err, &e) {
		t.Fatalf("got %v", err)
	}
}
