// Package fakeaws answers the few AWS calls Shirase makes, from memory. It backs
// the demo mode and the tests, so both go through the real AWS SDK.
package fakeaws

import (
	"crypto/md5" //nolint:gosec // SQS checksums are MD5
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

const arn = "arn:aws:sns:us-east-1:000000000000:"

type server struct {
	mu         sync.Mutex
	identities map[string]time.Time // name to creation
	messages   map[string]string    // SQS message id to body
}

// New returns a fake where a new domain is verified after a few seconds, and
// where bounce@, complaint@ and reject@ behave like the SES mailbox simulator.
func New() http.Handler {
	s := &server{identities: map[string]time.Time{}, messages: map[string]string{}}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v2/email/account", func(w http.ResponseWriter, _ *http.Request) {
		reply(w, map[string]any{"ProductionAccessEnabled": false, "SendingEnabled": true,
			"SendQuota": map[string]any{"Max24HourSend": 200, "MaxSendRate": 20, "SentLast24Hours": 0}})
	})
	mux.HandleFunc("POST /v2/email/identities", s.createIdentity)
	mux.HandleFunc("GET /v2/email/identities/{name}", s.identity)
	mux.HandleFunc("POST /v2/email/identities/{name}/dns-setup-url", func(w http.ResponseWriter, _ *http.Request) {
		reply(w, map[string]any{"DnsProvider": "Demo DNS", "SetupUrl": "https://example.com/", "SetupRecords": struct{}{}})
	})
	mux.HandleFunc("POST /v2/email/outbound-emails", s.send)
	mux.HandleFunc("/v2/email/configuration-sets", func(w http.ResponseWriter, _ *http.Request) { reply(w, struct{}{}) })
	mux.HandleFunc("/v2/email/configuration-sets/", func(w http.ResponseWriter, _ *http.Request) { reply(w, struct{}{}) })
	mux.HandleFunc("/", s.snsOrSQS)
	return mux
}

func reply(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

func fail(w http.ResponseWriter, status int, code, message string) {
	w.Header().Set("X-Amzn-ErrorType", code)
	w.WriteHeader(status)
	reply(w, map[string]string{"message": message})
}

func (s *server) createIdentity(w http.ResponseWriter, r *http.Request) {
	var in struct{ EmailIdentity string }
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		fail(w, 400, "BadRequestException", err.Error())
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.identities[in.EmailIdentity]; ok {
		fail(w, 400, "AlreadyExistsException", "already exists")
		return
	}
	s.identities[in.EmailIdentity] = time.Now()
	reply(w, struct{}{})
}

func (s *server) identity(w http.ResponseWriter, r *http.Request) {
	name, _ := url.PathUnescape(r.PathValue("name"))
	s.mu.Lock()
	created, ok := s.identities[name]
	s.mu.Unlock()
	if !ok {
		fail(w, 404, "NotFoundException", "not found")
		return
	}
	verified := time.Since(created) > 5*time.Second
	status := "PENDING"
	if verified {
		status = "SUCCESS"
	}
	reply(w, map[string]any{"VerifiedForSendingStatus": verified, "VerificationStatus": status,
		"DkimAttributes": map[string]any{"Status": status, "Tokens": []string{"demo1", "demo2", "demo3"}}})
}

func (s *server) send(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Destination struct{ ToAddresses []string }
		EmailTags   []struct{ Name, Value string }
	}
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil || len(in.Destination.ToAddresses) == 0 {
		fail(w, 400, "BadRequestException", "invalid email")
		return
	}
	to := in.Destination.ToAddresses[0]
	if strings.HasPrefix(to, "reject@") {
		fail(w, 400, "MessageRejected", "Email address is not verified.")
		return
	}
	tags := map[string][]string{}
	for _, t := range in.EmailTags {
		tags[t.Name] = []string{t.Value}
	}
	now := time.Now().UTC()
	event := map[string]any{"eventType": "Delivery", "mail": map[string]any{"tags": tags},
		"delivery": map[string]any{"timestamp": now, "recipients": []string{to}, "smtpResponse": "250 2.6.0 Message received"}}
	switch {
	case strings.HasPrefix(to, "bounce@"):
		event["eventType"] = "Bounce"
		event["bounce"] = map[string]any{"timestamp": now, "bounceType": "Permanent", "bouncedRecipients": []any{
			map[string]string{"emailAddress": to, "diagnosticCode": "smtp; 550 5.1.1 user unknown"}}}
	case strings.HasPrefix(to, "complaint@"):
		event["eventType"] = "Complaint"
		event["complaint"] = map[string]any{"timestamp": now, "complainedRecipients": []any{map[string]string{"emailAddress": to}}}
	}
	body, _ := json.Marshal(event)
	s.mu.Lock()
	s.messages[rand.Text()] = string(body)
	s.mu.Unlock()
	reply(w, map[string]string{"MessageId": "fake-" + rand.Text()})
}

func (s *server) snsOrSQS(w http.ResponseWriter, r *http.Request) {
	switch _, action, _ := strings.Cut(r.Header.Get("X-Amz-Target"), "."); action {
	case "":
		s.sns(w, r)
	case "CreateQueue":
		reply(w, map[string]string{"QueueUrl": "http://" + r.Host + "/queue"})
	case "ReceiveMessage":
		s.receive(w, r)
	case "DeleteMessage":
		var in struct{ ReceiptHandle string }
		_ = json.NewDecoder(r.Body).Decode(&in)
		s.mu.Lock()
		delete(s.messages, in.ReceiptHandle)
		s.mu.Unlock()
		reply(w, struct{}{})
	default:
		fail(w, 400, "InvalidAction", action)
	}
}

func (s *server) receive(w http.ResponseWriter, r *http.Request) {
	_, _ = io.Copy(io.Discard, r.Body) // or the server does not notice that the client left
	for range 200 {                    // long polling, 20 seconds at most
		s.mu.Lock()
		var out []map[string]string
		for id, body := range s.messages {
			sum := md5.Sum([]byte(body)) //nolint:gosec // see the import
			out = append(out, map[string]string{"MessageId": id, "ReceiptHandle": id, "Body": body, "MD5OfBody": hex.EncodeToString(sum[:])})
			if len(out) == 10 {
				break
			}
		}
		s.mu.Unlock()
		if len(out) > 0 {
			reply(w, map[string]any{"Messages": out})
			return
		}
		select {
		case <-time.After(100 * time.Millisecond):
		case <-r.Context().Done():
			return
		}
	}
	reply(w, struct{}{})
}

func (s *server) sns(w http.ResponseWriter, r *http.Request) {
	action := r.FormValue("Action")
	result := ""
	switch action {
	case "CreateTopic":
		result = "<TopicArn>" + arn + "demo</TopicArn>"
	case "Subscribe":
		result = "<SubscriptionArn>" + arn + "demo:1</SubscriptionArn>"
	case "Publish":
		result = "<MessageId>fake-" + rand.Text() + "</MessageId>"
	case "GetSMSSandboxAccountStatus":
		result = "<IsInSandbox>false</IsInSandbox>"
	}
	w.Header().Set("Content-Type", "text/xml")
	_, _ = fmt.Fprintf(w, "<%[1]sResponse><%[1]sResult>%[2]s</%[1]sResult></%[1]sResponse>", action, result)
}
