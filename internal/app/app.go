// Package app is Shirase itself: the HTTP API, the bricks and the background work.
package app

import (
	"context"
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strings"
	"sync/atomic"

	"github.com/ermos/shirase/internal/aws"
	"github.com/ermos/shirase/internal/store"
)

type Config struct {
	AdminUsername string
	AdminPassword string // replaces the stored one when set
	RetentionDays int
	Demo          bool
}

type App struct {
	cfg      Config
	store    *store.Store
	aws      atomic.Pointer[aws.Client] // nil until connected
	rateBits atomic.Uint64
	bricks   map[string]brick
	wake     map[string]chan struct{} // tells the send loop of a channel there is something new
	push     *pushBrick
	login    chan struct{} // one password check at a time
}

func New(st *store.Store, cfg Config) (*App, error) {
	a := &App{cfg: cfg, store: st, wake: map[string]chan struct{}{}, login: make(chan struct{}, 1)}
	a.setRate(1)
	push, err := newPushBrick(st)
	if err != nil {
		return nil, err
	}
	a.push = push
	a.bricks = map[string]brick{
		"email":    emailBrick{a},
		"sms":      smsBrick{a},
		"slack":    slackBrick(st),
		"discord":  discordBrick(st),
		"push":     push,
		"whatsapp": whatsAppBrick{st, newHookClient()},
	}
	for channel := range a.bricks {
		a.wake[channel] = make(chan struct{}, 1)
	}
	if cfg.AdminPassword != "" {
		if err := a.overridePassword(cfg.AdminUsername, cfg.AdminPassword); err != nil {
			return nil, err
		}
	}
	if cfg.Demo { // the fake forgets everything on restart
		_, err := a.connect(context.Background(), aws.Config{Region: "us-east-1", AccessKeyID: "demo", SecretAccessKey: "demo"})
		return a, err
	}
	return a, a.loadAWS(context.Background())
}

// loadAWS uses the saved connection, if it is not already in use.
func (a *App) loadAWS(ctx context.Context) error {
	if a.cfg.Demo {
		return nil
	}
	saved, err := a.store.Setting("aws")
	if err != nil || saved == "" {
		return err
	}
	var cfg aws.Config
	if err := json.Unmarshal([]byte(saved), &cfg); err != nil {
		return err
	}
	if c := a.aws.Load(); c != nil && c.Config == cfg {
		return nil
	}
	c, err := aws.New(ctx, cfg)
	if err != nil {
		return err
	}
	a.aws.Store(c)
	return nil
}

func (a *App) setRate(r float64) { a.rateBits.Store(math.Float64bits(r)) }
func (a *App) rate() float64     { return math.Float64frombits(a.rateBits.Load()) }

// connect checks the credentials and prepares the AWS account.
func (a *App) connect(ctx context.Context, cfg aws.Config) (aws.Account, error) {
	// Two Shirase on the same AWS account must not share a queue.
	if _, err := a.store.InitSetting("instance", strings.ToLower(rand.Text()[:10])); err != nil {
		return aws.Account{}, err
	}
	instance, err := a.store.Setting("instance")
	if err != nil {
		return aws.Account{}, err
	}
	cfg.Name = "shirase-" + instance

	c, err := aws.New(ctx, cfg)
	if err != nil {
		return aws.Account{}, err
	}
	account, err := c.WaitForKey(ctx)
	if err != nil {
		return account, err
	}
	if err := c.Provision(ctx); err != nil {
		return account, err
	}
	saved, err := json.Marshal(c.Config) //nolint:gosec // only goes to our database
	if err != nil {
		return account, err
	}
	if !a.cfg.Demo {
		if err := a.store.SetSetting("aws", string(saved)); err != nil {
			return account, err
		}
	}
	a.setRate(account.Rate)
	a.aws.Store(c)
	return account, nil
}

// Passwords are stored as "salt.key", both in base64.

const minPassword = 10

func hashPassword(password string, salt []byte) (string, error) {
	key, err := pbkdf2.Key(sha256.New, password, salt, 600_000, 32)
	return base64.RawStdEncoding.EncodeToString(salt) + "." + base64.RawStdEncoding.EncodeToString(key), err
}

func newPasswordHash(password string) (string, error) {
	if len(password) < minPassword {
		return "", invalid("The password needs at least %d characters.", minPassword)
	}
	salt := make([]byte, 16)
	_, _ = rand.Read(salt) // never fails, see its documentation
	return hashPassword(password, salt)
}

// checkPassword takes as long for an unknown user, not to tell which ones exist.
func (a *App) checkPassword(user, password string) (bool, error) {
	saved, err := a.store.Password(user)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return false, err
	}
	encoded, _, _ := strings.Cut(saved, ".")
	salt, err := base64.RawStdEncoding.DecodeString(encoded)
	if err != nil {
		return false, err
	}
	got, err := hashPassword(password, salt)
	return subtle.ConstantTimeCompare([]byte(got), []byte(saved)) == 1, err
}

func (a *App) overridePassword(user, password string) error {
	user, err := checkUsername(user)
	if err != nil {
		return fmt.Errorf("ADMIN_USERNAME is not valid: %w", err)
	}
	same, err := a.checkPassword(user, password)
	if err != nil || same {
		return err
	}
	hash, err := newPasswordHash(password)
	if err != nil {
		return fmt.Errorf("ADMIN_PASSWORD is not valid: %w", err)
	}
	return a.store.SetPassword(user, hash)
}
