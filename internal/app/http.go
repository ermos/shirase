package app

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/mail"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/ermos/shirase/internal/aws"
	"github.com/ermos/shirase/internal/store"
)

const (
	maxBody       = 10 << 20
	sessionCookie = "shirase_session"
	sessionTTL    = 30 * 24 * time.Hour
)

var (
	domainPattern = regexp.MustCompile(`^([a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?\.)+[a-z][a-z0-9-]*[a-z0-9]$`)
	regionPattern = regexp.MustCompile(`^[a-z]{2}(-[a-z]+)+-\d$`)
)

type httpError struct {
	Status  int    `json:"statusCode"`
	Name    string `json:"name"`
	Message string `json:"message"`
}

func (e *httpError) Error() string { return e.Message }

func invalid(format string, args ...any) error {
	return &httpError{http.StatusUnprocessableEntity, "validation_error", fmt.Sprintf(format, args...)}
}

type handler func(w http.ResponseWriter, r *http.Request) (any, error)

func (h handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, maxBody)
	out, err := h(w, r)
	status := http.StatusOK
	if err != nil {
		var he *httpError
		switch {
		case errors.As(err, &he):
		case errors.Is(err, store.ErrNotFound):
			he = &httpError{http.StatusNotFound, "not_found", "This does not exist."}
		default:
			log.Printf("%s %s: %v", r.Method, r.URL.Path, err)
			he = &httpError{http.StatusInternalServerError, "internal_error", "Something broke on the server. Its logs say what."}
		}
		out, status = he, he.Status
	}
	if out == nil {
		out = struct{}{}
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(out)
}

func decode(r *http.Request, v any) error {
	body, err := io.ReadAll(r.Body)
	if err == nil {
		if bytes.Contains(body, []byte(`\u0000`)) { // PostgreSQL has no room for it
			return invalid("The request holds a null character.")
		}
		d := json.NewDecoder(bytes.NewReader(body))
		d.DisallowUnknownFields() // an ignored "attachments" would be worse than an error
		err = d.Decode(v)
	}
	var tooBig *http.MaxBytesError
	switch {
	case err == nil:
		return nil
	case errors.As(err, &tooBig):
		return &httpError{http.StatusRequestEntityTooLarge, "too_large", "The request is over 10 MB."}
	case errors.Is(err, io.EOF):
		return invalid("The request has no body.")
	}
	return invalid("The request is not valid: %s.", strings.TrimPrefix(err.Error(), "json: "))
}

// Handler serves the API, and ui for everything else.
func (a *App) Handler(ui http.Handler) http.Handler {
	mux := http.NewServeMux()
	public := func(pattern string, h handler) { mux.Handle(pattern, h) }
	admin := func(pattern string, h handler) { mux.Handle(pattern, a.requireSession(h)) }
	project := func(method, path string, h handler) {
		mux.Handle(method+" /api/projects/{project}"+path, a.requireSession(a.requireProject(h)))
	}
	api := func(pattern string, h handler) { mux.Handle(pattern, a.requireAPIKey(h)) }

	public("GET /healthz", func(_ http.ResponseWriter, r *http.Request) (any, error) {
		return nil, a.store.Ping(r.Context())
	})
	public("GET /api/status", a.status)
	public("POST /api/setup", a.setup)
	public("POST /api/login", a.logIn)
	public("POST /api/logout", a.logOut)
	public("/api/", func(http.ResponseWriter, *http.Request) (any, error) { return nil, store.ErrNotFound })

	admin("GET /api/aws", a.getAWS)
	admin("POST /api/aws", a.setAWS)
	admin("PUT /api/password", a.changePassword)
	admin("GET /api/users", a.listUsers)
	admin("POST /api/users", a.addUser)
	admin("DELETE /api/users/{name}", a.deleteUser)
	admin("GET /api/projects", func(http.ResponseWriter, *http.Request) (any, error) { return a.store.Projects() })
	admin("POST /api/projects", a.addProject)

	project("GET", "", func(_ http.ResponseWriter, r *http.Request) (any, error) { return a.store.Project(projectID(r)) })
	project("PUT", "", a.updateProject)
	project("DELETE", "", func(_ http.ResponseWriter, r *http.Request) (any, error) {
		return nil, a.store.DeleteProject(projectID(r))
	})
	project("GET", "/bricks", a.listBricks)
	project("GET", "/senders", func(_ http.ResponseWriter, r *http.Request) (any, error) { return a.store.Senders(projectID(r)) })
	project("POST", "/senders", a.addSender)
	project("POST", "/senders/{name}/check", a.checkSender)
	project("POST", "/senders/{name}/dns", a.setUpDNS)
	project("DELETE", "/senders/{name}", func(_ http.ResponseWriter, r *http.Request) (any, error) {
		return nil, a.store.DeleteSender(projectID(r), r.PathValue("name"))
	})
	project("GET", "/destinations/{channel}", a.listDestinations)
	project("POST", "/destinations/{channel}", a.addDestination)
	project("DELETE", "/destinations/{channel}/{name}", a.deleteDestination)
	project("GET", "/whatsapp", a.getWhatsApp)
	project("PUT", "/whatsapp", a.setWhatsApp)
	project("DELETE", "/whatsapp", func(_ http.ResponseWriter, r *http.Request) (any, error) {
		return nil, a.store.DeleteWhatsApp(projectID(r))
	})
	project("GET", "/alerts", func(_ http.ResponseWriter, r *http.Request) (any, error) { return a.store.AlertChannels(projectID(r)) })
	project("POST", "/alerts", a.saveAlertChannel)
	project("DELETE", "/alerts/{id}", func(_ http.ResponseWriter, r *http.Request) (any, error) {
		return nil, a.store.DeleteAlertChannel(projectID(r), r.PathValue("id"))
	})
	project("POST", "/alerts/{id}/test", a.testAlertChannel)
	project("GET", "/push", a.getPush)
	project("POST", "/push/subscriptions", a.subscribe)
	project("GET", "/overview", a.overview)
	project("GET", "/messages", a.listMessages)
	project("POST", "/messages", a.sendMessage)
	project("GET", "/messages/{id}", a.getMessage)
	project("POST", "/messages/{id}/retry", a.retryMessage)
	project("POST", "/retry-failed", func(_ http.ResponseWriter, r *http.Request) (any, error) {
		n, err := a.store.RetryFailed(projectID(r), "", defaultTTL)
		return map[string]int64{"queued": n}, err
	})
	project("GET", "/keys", func(_ http.ResponseWriter, r *http.Request) (any, error) { return a.store.APIKeys(projectID(r)) })
	project("POST", "/keys", a.addKey)
	project("DELETE", "/keys/{id}", func(_ http.ResponseWriter, r *http.Request) (any, error) {
		return nil, a.store.DeleteAPIKey(projectID(r), r.PathValue("id"))
	})
	project("GET", "/webhooks", func(_ http.ResponseWriter, r *http.Request) (any, error) { return a.store.Webhooks(projectID(r)) })
	project("POST", "/webhooks", a.addWebhook)
	project("DELETE", "/webhooks/{id}", func(_ http.ResponseWriter, r *http.Request) (any, error) {
		return nil, a.store.DeleteWebhook(projectID(r), r.PathValue("id"))
	})

	api("POST /api/v1/messages", a.sendMessage)
	api("GET /api/v1/messages", a.findMessage)
	api("GET /api/v1/messages/{id}", a.getMessage)
	api("POST /api/v1/alerts", a.raiseAlert)
	api("POST /api/v1/push/subscriptions", a.subscribe)

	mux.Handle("/", ui)

	return http.NewCrossOriginProtection().Handler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Security-Policy",
			"default-src 'self'; style-src 'self' 'unsafe-inline'; img-src * data:; frame-ancestors 'none'; base-uri 'none'")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Referrer-Policy", "no-referrer")
		mux.ServeHTTP(w, r)
	}))
}

// Access

type projectKey struct{}

// projectID is the project named by the API key, or by the path in the dashboard.
func projectID(r *http.Request) string { return r.Context().Value(projectKey{}).(string) }

func withProject(r *http.Request, id string) *http.Request {
	return r.WithContext(context.WithValue(r.Context(), projectKey{}, id))
}

func (a *App) requireProject(next handler) handler {
	return func(w http.ResponseWriter, r *http.Request) (any, error) {
		p, err := a.store.Project(r.PathValue("project"))
		if err != nil {
			return nil, err
		}
		return next(w, withProject(r, p.ID))
	}
}

func (a *App) requireAPIKey(next handler) handler {
	return func(w http.ResponseWriter, r *http.Request) (any, error) {
		token, _ := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		project, err := a.store.UseAPIKey(token)
		if errors.Is(err, store.ErrNotFound) {
			return nil, &httpError{http.StatusUnauthorized, "invalid_api_key", "The API key is missing or not valid."}
		}
		if err != nil {
			return nil, err
		}
		return next(w, withProject(r, project))
	}
}

// AWS

func (a *App) client() (*aws.Client, error) {
	if c := a.aws.Load(); c != nil {
		return c, nil
	}
	return nil, &httpError{http.StatusConflict, "not_connected", "Connect Shirase to AWS first."}
}

func awsError(err error) error {
	return &httpError{http.StatusBadGateway, "aws_error", "AWS answered: " + aws.Explain(err)}
}

func (a *App) getAWS(_ http.ResponseWriter, r *http.Request) (any, error) {
	c, err := a.client()
	if err != nil {
		return nil, err
	}
	account, err := c.Account(r.Context())
	if err != nil {
		return nil, awsError(err)
	}
	out := map[string]any{"region": c.Config.Region, "access_key_id": c.Config.AccessKeyID, "name": c.Config.Name, "account": account}
	if sandbox, err := c.SMSSandbox(r.Context()); err != nil {
		log.Printf("read the SMS sandbox status: %v", err) // the rest is still worth showing
	} else {
		out["sms_sandbox"] = sandbox
	}
	return out, nil
}

func (a *App) setAWS(_ http.ResponseWriter, r *http.Request) (any, error) {
	var in struct {
		Region          string `json:"region"`
		AccessKeyID     string `json:"access_key_id"`
		SecretAccessKey string `json:"secret_access_key"`
	}
	if err := decode(r, &in); err != nil {
		return nil, err
	}
	if a.cfg.Demo {
		return nil, invalid("The demo is not connected to AWS. Start Shirase without DEMO=1.")
	}
	if !regionPattern.MatchString(in.Region) {
		return nil, invalid("Choose a region.")
	}
	in.AccessKeyID, in.SecretAccessKey = strings.TrimSpace(in.AccessKeyID), strings.TrimSpace(in.SecretAccessKey)
	if (in.AccessKeyID == "") != (in.SecretAccessKey == "") {
		return nil, invalid("Fill both the access key and its secret.")
	}
	account, err := a.connect(r.Context(), aws.Config{Region: in.Region, AccessKeyID: in.AccessKeyID, SecretAccessKey: in.SecretAccessKey})
	if err != nil {
		log.Printf("connect to AWS: %v", err)
		return nil, awsError(err)
	}
	return account, nil
}

// Projects

func checkProjectName(name string) (string, error) {
	name = strings.TrimSpace(name)
	if name == "" || len(name) > 100 {
		return "", invalid("Give the project a name of at most 100 characters.")
	}
	return name, nil
}

func (a *App) addProject(_ http.ResponseWriter, r *http.Request) (any, error) {
	var in struct {
		Name string `json:"name"`
	}
	if err := decode(r, &in); err != nil {
		return nil, err
	}
	name, err := checkProjectName(in.Name)
	if err != nil {
		return nil, err
	}
	id, err := a.store.CreateProject(name)
	return map[string]string{"id": id}, err
}

// updateProject changes only the fields it is given.
func (a *App) updateProject(_ http.ResponseWriter, r *http.Request) (any, error) {
	var in struct {
		Name        *string `json:"name"`
		DefaultFrom *string `json:"default_from"`
	}
	if err := decode(r, &in); err != nil {
		return nil, err
	}
	p, err := a.store.Project(projectID(r))
	if err != nil {
		return nil, err
	}
	if in.Name != nil {
		if p.Name, err = checkProjectName(*in.Name); err != nil {
			return nil, err
		}
	}
	if in.DefaultFrom != nil {
		p.DefaultFrom = strings.TrimSpace(*in.DefaultFrom)
		if p.DefaultFrom != "" {
			if _, err := mail.ParseAddress(p.DefaultFrom); err != nil {
				return nil, invalid("Give an address, such as contact@example.com or Name <contact@example.com>.")
			}
		}
	}
	return p, a.store.UpdateProject(p)
}

// Senders

func takenSender(name string, by *store.TakenError) error {
	return &httpError{http.StatusConflict, "sender_taken",
		name + " already belongs to the project " + by.Project + ". A domain has one project only: remove it there first."}
}

func (a *App) addSender(_ http.ResponseWriter, r *http.Request) (any, error) {
	var in struct {
		Name string `json:"name"`
	}
	if err := decode(r, &in); err != nil {
		return nil, err
	}
	name := strings.ToLower(strings.TrimSpace(in.Name))
	domain := name
	if strings.Contains(name, "@") {
		parsed, err := mail.ParseAddress(name)
		if err != nil || parsed.Address != name {
			return nil, invalid("%q is not an email address.", name)
		}
		domain = name[strings.LastIndex(name, "@")+1:]
	}
	if !domainPattern.MatchString(domain) {
		return nil, invalid("%q is not a domain.", domain)
	}
	c, err := a.client()
	if err != nil {
		return nil, err
	}
	// Asked first: AWS would send its email to the address.
	var taken *store.TakenError
	if err := a.store.CheckSender(projectID(r), name); errors.As(err, &taken) {
		return nil, takenSender(name, taken)
	} else if err != nil {
		return nil, err
	}
	s, err := c.CreateSender(r.Context(), name)
	if err != nil {
		return nil, awsError(err)
	}
	s.ProjectID = projectID(r)
	if err := a.store.AddSender(s); errors.As(err, &taken) {
		return nil, takenSender(name, taken)
	} else if err != nil {
		return nil, err
	}
	return s, nil
}

func (a *App) checkSender(_ http.ResponseWriter, r *http.Request) (any, error) {
	c, err := a.client()
	if err != nil {
		return nil, err
	}
	s, err := a.refreshSender(r.Context(), c, r.PathValue("name"))
	if err != nil {
		return nil, awsError(err)
	}
	return s, nil
}

func (a *App) setUpDNS(_ http.ResponseWriter, r *http.Request) (any, error) {
	c, err := a.client()
	if err != nil {
		return nil, err
	}
	link, err := c.DNSSetupURL(r.Context(), r.PathValue("name"))
	if err != nil {
		return nil, awsError(err)
	}
	if !strings.HasPrefix(link, "https://") {
		return nil, invalid("AWS cannot set up the DNS provider of this domain. Add the records below by hand.")
	}
	return map[string]string{"url": link}, nil
}

// Messages

type messageBody struct {
	Channel string     `json:"channel"`
	From    string     `json:"from"`
	To      store.List `json:"to"`
	Cc      store.List `json:"cc"`
	Bcc     store.List `json:"bcc"`
	ReplyTo store.List `json:"reply_to"`
	Subject string     `json:"subject"`
	HTML    string     `json:"html"`
	Text    string     `json:"text"`
	URL     string     `json:"url"`
	// How long to keep trying, in seconds. A login code is useless an hour later.
	ExpiresIn *int `json:"expires_in"`
}

func (a *App) sendMessage(_ http.ResponseWriter, r *http.Request) (any, error) {
	var in messageBody
	if err := decode(r, &in); err != nil {
		return nil, err
	}
	b, ok := a.bricks[in.Channel]
	if !ok {
		return nil, invalid(`"channel" must be email, sms, slack, discord, whatsapp or push.`)
	}
	key := r.Header.Get("Idempotency-Key")
	if len(key) > 256 || !utf8.ValidString(key) {
		return nil, invalid("Idempotency-Key must be at most 256 characters.")
	}
	ttl := defaultTTL
	if in.ExpiresIn != nil {
		ttl = time.Duration(*in.ExpiresIn) * time.Second
		if *in.ExpiresIn < 10 || *in.ExpiresIn > 7*24*60*60 {
			return nil, invalid(`"expires_in" must be between 10 seconds and 7 days.`)
		}
	}
	m := store.Message{
		ProjectID: projectID(r), ExpiresAt: time.Now().Add(ttl),
		Channel: in.Channel, IdempotencyKey: key, From: in.From, To: in.To, Cc: in.Cc, Bcc: in.Bcc, ReplyTo: in.ReplyTo,
		Subject: in.Subject, HTML: in.HTML, Text: in.Text, URL: in.URL,
	}
	if err := b.check(&m); err != nil {
		return nil, err
	}
	id, err := a.store.Enqueue(m)
	if err != nil {
		return nil, err
	}
	select {
	case a.wake[in.Channel] <- struct{}{}:
	default:
	}
	return map[string]string{"id": id}, nil
}

type messageWithEvents struct {
	store.Message
	Events []store.Event `json:"events"`
}

func (a *App) getMessage(_ http.ResponseWriter, r *http.Request) (any, error) {
	m, events, err := a.store.Message(projectID(r), r.PathValue("id"), "")
	return messageWithEvents{m, events}, err
}

// findMessage lets an app follow a message by its own reference, without having
// to remember our id.
func (a *App) findMessage(_ http.ResponseWriter, r *http.Request) (any, error) {
	key := r.URL.Query().Get("idempotency_key")
	if key == "" {
		return nil, invalid(`Give the "idempotency_key" of the message.`)
	}
	m, events, err := a.store.Message(projectID(r), "", key)
	return messageWithEvents{m, events}, err
}

func (a *App) retryMessage(_ http.ResponseWriter, r *http.Request) (any, error) {
	n, err := a.store.RetryFailed(projectID(r), r.PathValue("id"), defaultTTL)
	if err == nil && n == 0 {
		return nil, invalid("Only a failed message can be sent again.")
	}
	return nil, err
}

func (a *App) listMessages(_ http.ResponseWriter, r *http.Request) (any, error) {
	q := r.URL.Query()
	before, _ := strconv.ParseInt(q.Get("before"), 10, 64) // 0, the newest, by default
	return a.store.Messages(projectID(r), store.Filter{
		Search: q.Get("q"), Channel: q.Get("channel"), Status: q.Get("status"), Before: before, Limit: 50,
	})
}

func (a *App) overview(_ http.ResponseWriter, r *http.Request) (any, error) {
	counts, err := a.store.Counts(projectID(r), time.Now().AddDate(0, 0, -7))
	if err != nil {
		return nil, err
	}
	recent, err := a.store.Messages(projectID(r), store.Filter{Limit: 200})
	return map[string]any{"counts": counts, "recent": recent}, err
}

// Bricks

// listBricks tells which channels can send right now.
func (a *App) listBricks(_ http.ResponseWriter, r *http.Request) (any, error) {
	project := projectID(r)
	senders, err := a.store.Senders(project)
	if err != nil {
		return nil, err
	}
	slack, err := a.store.Destinations(project, "slack")
	if err != nil {
		return nil, err
	}
	discord, err := a.store.Destinations(project, "discord")
	if err != nil {
		return nil, err
	}
	people, err := a.store.CountSubscriptions(project)
	if err != nil {
		return nil, err
	}
	_, err = a.store.WhatsApp(project)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return nil, err
	}
	whatsApp := err == nil
	connected := a.aws.Load() != nil
	verified := slices.ContainsFunc(senders, func(s store.Sender) bool { return s.Status == "verified" })
	return map[string]bool{
		"email": connected && verified, "sms": connected, "slack": len(slack) > 0, "discord": len(discord) > 0, "push": people > 0,
		"whatsapp": whatsApp,
	}, nil
}

func (a *App) hook(r *http.Request) (hookBrick, error) {
	b, ok := a.bricks[r.PathValue("channel")].(hookBrick)
	if !ok {
		return b, store.ErrNotFound
	}
	return b, nil
}

func (a *App) listDestinations(_ http.ResponseWriter, r *http.Request) (any, error) {
	b, err := a.hook(r)
	if err != nil {
		return nil, err
	}
	return a.store.Destinations(projectID(r), b.channel)
}

func (a *App) addDestination(_ http.ResponseWriter, r *http.Request) (any, error) {
	b, err := a.hook(r)
	if err != nil {
		return nil, err
	}
	var in struct {
		Name string `json:"name"`
		URL  string `json:"url"`
	}
	if err := decode(r, &in); err != nil {
		return nil, err
	}
	name := strings.TrimPrefix(strings.TrimSpace(in.Name), "#")
	if name == "" || len(name) > 100 {
		return nil, invalid("Give a name of at most 100 characters.")
	}
	address := strings.TrimSpace(in.URL)
	if !b.address.MatchString(address) {
		return nil, invalid("This is not a %s webhook address. It looks like %s", b.label, b.example)
	}
	return nil, a.store.SaveDestination(projectID(r), b.channel, name, address)
}

func (a *App) deleteDestination(_ http.ResponseWriter, r *http.Request) (any, error) {
	return nil, a.store.DeleteDestination(projectID(r), r.PathValue("channel"), r.PathValue("name"))
}

func (a *App) getPush(_ http.ResponseWriter, r *http.Request) (any, error) {
	n, err := a.store.CountSubscriptions(projectID(r))
	return map[string]any{"public_key": a.push.PublicKey, "subscribers": n}, err
}

func (a *App) subscribe(_ http.ResponseWriter, r *http.Request) (any, error) {
	var in struct {
		To           string `json:"to"`
		Subscription struct {
			Endpoint       string `json:"endpoint"`
			ExpirationTime any    `json:"expirationTime"`
			Keys           struct {
				P256dh string `json:"p256dh"`
				Auth   string `json:"auth"`
			} `json:"keys"`
		} `json:"subscription"`
	}
	if err := decode(r, &in); err != nil {
		return nil, err
	}
	if in.To == "" || len(in.To) > 256 {
		return nil, invalid(`"to" must be your own id for this person, of at most 256 characters.`)
	}
	s := store.Subscription{Endpoint: in.Subscription.Endpoint, P256dh: in.Subscription.Keys.P256dh, Auth: in.Subscription.Keys.Auth}
	if err := checkSubscription(s); err != nil {
		return nil, err
	}
	return nil, a.store.SaveSubscription(projectID(r), in.To, s)
}

// Keys and webhooks

func (a *App) addKey(_ http.ResponseWriter, r *http.Request) (any, error) {
	var in struct {
		Name string `json:"name"`
	}
	if err := decode(r, &in); err != nil {
		return nil, err
	}
	name := strings.TrimSpace(in.Name)
	if name == "" || len(name) > 100 {
		return nil, invalid("Give the key a name of at most 100 characters.")
	}
	token, err := a.store.CreateAPIKey(projectID(r), name)
	return map[string]string{"token": token}, err
}

func (a *App) addWebhook(_ http.ResponseWriter, r *http.Request) (any, error) {
	var in struct {
		URL string `json:"url"`
	}
	if err := decode(r, &in); err != nil {
		return nil, err
	}
	u, err := url.Parse(strings.TrimSpace(in.URL))
	if err != nil || u.Host == "" || (u.Scheme != "https" && u.Scheme != "http") {
		return nil, invalid("Give a full address, such as https://example.com/webhooks.")
	}
	return nil, a.store.CreateWebhook(projectID(r), u.String())
}
