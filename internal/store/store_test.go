package store_test

import (
	"encoding/json"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/ermos/shirase/internal/store"
	"github.com/ermos/shirase/internal/storetest"
)

func project(t *testing.T, s *store.Store) string {
	t.Helper()
	id, err := s.CreateProject("toto")
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func enqueue(t *testing.T, s *store.Store, m store.Message) string {
	t.Helper()
	m.Channel, m.To, m.ExpiresAt = "email", store.List{"c@d.co"}, time.Now().Add(time.Hour)
	id, err := s.Enqueue(m)
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func TestStatusNeverGoesBack(t *testing.T) {
	s := storetest.Open(t)
	p := project(t, s)
	id := enqueue(t, s, store.Message{ProjectID: p})
	add := func(eventID, kind, want string) {
		t.Helper()
		ev := store.Event{ID: eventID, MessageID: id, Type: kind, Details: json.RawMessage("{}"), CreatedAt: time.Now()}
		if err := s.AddEvent(ev, "", "", time.Hour); err != nil {
			t.Fatal(err)
		}
		if m, _, _ := s.Message(p, id, ""); m.Status != want {
			t.Fatalf("after %s: got %s, want %s", kind, m.Status, want)
		}
	}
	add("1", "delivered", "delivered")
	add("2", "sent", "delivered")
	add("3", "delayed", "delivered")
	add("4", "complained", "complained")
	add("5", "bounced", "complained")
	add("5", "bounced", "complained")
	if _, events, _ := s.Message(p, id, ""); len(events) != 5 {
		t.Fatalf("got %d events, want 5: the repeated one must be ignored", len(events))
	}
}

// Several workers never take the same message, unless one died with it.
func TestClaim(t *testing.T) {
	s := storetest.Open(t)
	p := project(t, s)
	const n = 40
	for range n {
		enqueue(t, s, store.Message{ProjectID: p})
	}
	var mu sync.Mutex
	seen := map[string]int{}
	claimAll := func(lease time.Duration) {
		var wg sync.WaitGroup
		for range 8 {
			wg.Go(func() {
				for {
					m, err := s.Claim("email", lease)
					if errors.Is(err, store.ErrNotFound) {
						return
					}
					if err != nil {
						t.Error(err)
						return
					}
					mu.Lock()
					seen[m.ID]++
					mu.Unlock()
				}
			})
		}
		wg.Wait()
	}
	claimAll(2 * time.Second)
	if len(seen) != n {
		t.Fatalf("got %d messages, want %d", len(seen), n)
	}
	for id, times := range seen {
		if times != 1 {
			t.Fatalf("%s was taken %d times", id, times)
		}
	}
	time.Sleep(2100 * time.Millisecond)
	claimAll(time.Minute)
	for id, times := range seen {
		if times != 2 {
			t.Fatalf("%s was not taken back after its lease: %d", id, times)
		}
	}
}

func TestSenderHasOneProject(t *testing.T) {
	s := storetest.Open(t)
	toto, tata := project(t, s), project(t, s)
	add := func(project, name string, free bool) {
		t.Helper()
		err := s.AddSender(store.Sender{ProjectID: project, Name: name, Status: "verified"})
		var taken *store.TakenError
		if (err == nil) != free || err != nil && !errors.As(err, &taken) {
			t.Errorf("%s: got %v, want free %v", name, err, free)
		}
	}
	add(toto, "toto.com", true)
	add(toto, "toto.com", true) // to try the DNS again
	add(toto, "me@gmail.com", true)
	add(tata, "toto.com", false)
	add(tata, "contact@toto.com", false)
	add(tata, "contact@deep.toto.com", false)
	add(tata, "gmail.com", false)
	add(tata, "you@gmail.com", true)
	add(tata, "nottoto.com", true)
	add(tata, "news.toto.com", true)
	add(tata, "hi@news.toto.com", true)
	for address, owner := range map[string]string{"a@toto.com": toto, "a@news.toto.com": tata, "a@x.news.toto.com": tata, "a@other.toto.com": toto} {
		for _, p := range []string{toto, tata} {
			if got, err := s.CanSendFrom(p, address); err != nil || got != (p == owner) {
				t.Errorf("%s: got %v for the wrong project (%v)", address, got, err)
			}
		}
	}
	if err := s.DeleteSender(toto, "toto.com"); err != nil {
		t.Fatal(err)
	}
	add(tata, "toto.com", true)
}

func TestProjectsAreIsolated(t *testing.T) {
	s := storetest.Open(t)
	toto, tata := project(t, s), project(t, s)
	for name, status := range map[string]string{"toto.com": "verified", "me@gmail.com": "verified", "later.io": "pending"} {
		if err := s.AddSender(store.Sender{ProjectID: toto, Name: name, Status: status}); err != nil {
			t.Fatal(err)
		}
	}
	for address, want := range map[string]bool{
		"contact@toto.com": true, "a@News.Toto.com": true, "me@gmail.com": true,
		"you@gmail.com": false, "a@nottoto.com": false, "a@later.io": false,
	} {
		if got, err := s.CanSendFrom(toto, address); err != nil || got != want {
			t.Errorf("%s: got %v, want %v (%v)", address, got, want, err)
		}
		if got, err := s.CanSendFrom(tata, address); err != nil || got {
			t.Errorf("another project can send from %s (%v)", address, err)
		}
	}

	first := enqueue(t, s, store.Message{ProjectID: toto, IdempotencyKey: "order-1"})
	if again := enqueue(t, s, store.Message{ProjectID: toto, IdempotencyKey: "order-1"}); again != first {
		t.Error("the same key made two messages")
	}
	if other := enqueue(t, s, store.Message{ProjectID: tata, IdempotencyKey: "order-1"}); other == first {
		t.Error("two projects share an idempotency key")
	}
	if _, _, err := s.Message(tata, first, ""); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("a project reads the message of another: %v", err)
	}
	if m, _, err := s.Message(toto, "", "order-1"); err != nil || m.ID != first {
		t.Errorf("not found by its key: %v", err)
	}
}
