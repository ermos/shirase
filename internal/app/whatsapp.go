package app

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"slices"
	"strings"

	"github.com/ermos/shirase/internal/store"
)

// WhatsApp, through the Cloud API of Meta. A business can only write first with a
// template that Meta approved, so every text goes in the one variable of ours.

const graphURL = "https://graph.facebook.com/v25.0/"

var (
	phoneIDPattern  = regexp.MustCompile(`^\d{5,20}$`)
	tokenPattern    = regexp.MustCompile(`^[!-~]{20,1000}$`)
	templatePattern = regexp.MustCompile(`^[a-z0-9_]{1,512}$`)
	languagePattern = regexp.MustCompile(`^[a-z]{2,3}(_[A-Z]{2})?$`)
	// Too fast, or Meta has a problem. These come with a status 400 too.
	metaTransient = []int{1, 2, 4, 80007, 130429, 131000, 131016, 131056, 131057, 133004}
)

type whatsAppBrick struct {
	store  *store.Store
	client *http.Client
}

func (whatsAppBrick) rate() float64 { return 20 }

func (b whatsAppBrick) check(m *store.Message) error {
	if err := checkFields(m, 1000); err != nil {
		return err
	}
	if err := checkPhone(m); err != nil {
		return err
	}
	_, err := b.store.WhatsApp(m.ProjectID)
	if errors.Is(err, store.ErrNotFound) {
		return invalid("Connect the WhatsApp brick of this project first.")
	}
	return err
}

func (b whatsAppBrick) send(ctx context.Context, m store.Message) (string, error) {
	w, err := b.store.WhatsApp(m.ProjectID)
	if errors.Is(err, store.ErrNotFound) {
		return "", permanent("The WhatsApp brick was disconnected.")
	}
	if err != nil {
		return "", err
	}
	type object = map[string]any
	var sent struct {
		Messages []struct {
			ID string `json:"id"`
		} `json:"messages"`
	}
	err = b.call(ctx, http.MethodPost, w.PhoneID+"/messages", w.Token, object{
		"messaging_product": "whatsapp", "to": m.To[0], "type": "template",
		"template": object{"name": w.Template, "language": object{"code": w.Language}, "components": []object{{
			"type": "body",
			// Meta refuses line breaks and long runs of spaces in a variable.
			"parameters": []object{{"type": "text", "text": strings.Join(strings.Fields(m.Text), " ")}},
		}}},
	}, &sent)
	if err != nil || len(sent.Messages) == 0 {
		return "", err
	}
	return sent.Messages[0].ID, nil
}

func (b whatsAppBrick) call(ctx context.Context, method, path, token string, in, out any) error {
	var body io.Reader
	if in != nil {
		encoded, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = bytes.NewReader(encoded)
	}
	req, err := http.NewRequestWithContext(ctx, method, graphURL+path, body)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	res, err := b.client.Do(req)
	if err != nil {
		return fmt.Errorf("WhatsApp does not answer: %w", err)
	}
	answer := readAnswer(res)
	var refusal struct {
		Error struct {
			Code    int    `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if res.StatusCode/100 != 2 && json.Unmarshal([]byte(answer), &refusal) == nil && refusal.Error.Message != "" {
		answer = refusal.Error.Message
		if slices.Contains(metaTransient, refusal.Error.Code) {
			return fmt.Errorf("WhatsApp answered: %s", answer)
		}
	}
	if err := statusError("WhatsApp", res.StatusCode, answer); err != nil {
		return err
	}
	_ = json.Unmarshal([]byte(answer), out) // accepted: an odd answer must not send it twice
	return nil
}

func (a *App) getWhatsApp(_ http.ResponseWriter, r *http.Request) (any, error) {
	w, err := a.store.WhatsApp(projectID(r))
	if errors.Is(err, store.ErrNotFound) {
		return map[string]bool{"connected": false}, nil
	}
	return map[string]any{"connected": true, "phone_id": w.PhoneID, "template": w.Template, "language": w.Language}, err
}

func (a *App) setWhatsApp(_ http.ResponseWriter, r *http.Request) (any, error) {
	var in store.WhatsApp
	if err := decode(r, &in); err != nil {
		return nil, err
	}
	for _, s := range []*string{&in.PhoneID, &in.Token, &in.Template, &in.Language} {
		*s = strings.TrimSpace(*s)
	}
	switch {
	case !phoneIDPattern.MatchString(in.PhoneID):
		return nil, invalid("The phone number ID is made of digits. It is not the phone number itself.")
	case !tokenPattern.MatchString(in.Token):
		return nil, invalid("This is not an access token.")
	case !templatePattern.MatchString(in.Template):
		return nil, invalid("A template name has only small letters, digits and underscores.")
	case !languagePattern.MatchString(in.Language):
		return nil, invalid("The language is a code such as en, en_US or fr.")
	}
	b := a.bricks["whatsapp"].(whatsAppBrick) //nolint:errcheck // set in New
	var phone struct{}
	if err := b.call(r.Context(), http.MethodGet, in.PhoneID+"?fields=id", in.Token, nil, &phone); err != nil {
		return nil, &httpError{http.StatusBadGateway, "whatsapp_error", err.Error()}
	}
	return nil, a.store.SaveWhatsApp(projectID(r), in)
}
