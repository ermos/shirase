package app

import (
	"context"
	"net/http"
	"regexp"
	"strings"
	"time"
)

var usernamePattern = regexp.MustCompile(`^[a-z0-9][a-z0-9._@+-]{0,63}$`)

// checkUsername also puts the name in the one form it is stored in.
func checkUsername(name string) (string, error) {
	name = strings.ToLower(strings.TrimSpace(name))
	if !usernamePattern.MatchString(name) {
		return "", invalid("A username is made of at most 64 letters, digits and . _ @ + -")
	}
	return name, nil
}

type userKey struct{}

// username is who is logged in.
func username(r *http.Request) string { return r.Context().Value(userKey{}).(string) }

// sessionUser is empty when nobody is logged in.
func (a *App) sessionUser(r *http.Request) (string, error) {
	c, err := r.Cookie(sessionCookie)
	if err != nil {
		return "", nil //nolint:nilerr // no cookie, no session
	}
	return a.store.SessionUser(c.Value)
}

func (a *App) requireSession(next handler) handler {
	return func(w http.ResponseWriter, r *http.Request) (any, error) {
		user, err := a.sessionUser(r)
		if err != nil {
			return nil, err
		}
		if user == "" {
			return nil, &httpError{http.StatusUnauthorized, "unauthorized", "Log in to continue."}
		}
		return next(w, r.WithContext(context.WithValue(r.Context(), userKey{}, user)))
	}
}

func setCookie(w http.ResponseWriter, r *http.Request, value string, maxAge int) {
	http.SetCookie(w, &http.Cookie{
		Name: sessionCookie, Value: value, Path: "/", MaxAge: maxAge, HttpOnly: true, SameSite: http.SameSiteStrictMode,
		Secure: r.TLS != nil || r.Header.Get("X-Forwarded-Proto") == "https",
	})
}

func (a *App) openSession(w http.ResponseWriter, r *http.Request, user string) error {
	token, err := a.store.CreateSession(user, sessionTTL)
	if err == nil {
		setCookie(w, r, token, int(sessionTTL.Seconds()))
	}
	return err
}

// status tells the UI which screen to show.
func (a *App) status(_ http.ResponseWriter, r *http.Request) (any, error) {
	claimed, err := a.store.HasUsers()
	if err != nil {
		return nil, err
	}
	user, err := a.sessionUser(r)
	return map[string]any{"claimed": claimed, "username": user, "demo": a.cfg.Demo}, err
}

type credentials struct {
	Username string `json:"username"`
	Password string `json:"password"`
}

// newUser reads a username and a password, and returns the hash of the latter.
func newUser(r *http.Request) (name, hash string, err error) {
	var in credentials
	if err := decode(r, &in); err != nil {
		return "", "", err
	}
	if name, err = checkUsername(in.Username); err != nil {
		return "", "", err
	}
	hash, err = newPasswordHash(in.Password)
	return name, hash, err
}

// setup lets the first visitor create the first user, once.
func (a *App) setup(w http.ResponseWriter, r *http.Request) (any, error) {
	claimed := &httpError{http.StatusConflict, "already_set_up", "This Shirase already has a user. Log in instead."}
	if has, err := a.store.HasUsers(); err != nil {
		return nil, err
	} else if has {
		return nil, claimed // before the slow hash, which anybody could ask for
	}
	name, hash, err := newUser(r)
	if err != nil {
		return nil, err
	}
	first, err := a.store.CreateUser(name, hash, true)
	if err != nil {
		return nil, err
	}
	if !first {
		return nil, claimed
	}
	return nil, a.openSession(w, r, name)
}

// tryPassword does one check at a time, with a pause after a wrong one: two
// guesses a second at most.
func (a *App) tryPassword(ctx context.Context, user, password string) (bool, error) {
	select {
	case a.login <- struct{}{}:
		defer func() { <-a.login }()
	case <-ctx.Done():
		return false, ctx.Err()
	}
	ok, err := a.checkPassword(user, password)
	if err == nil && !ok {
		sleep(ctx, 500*time.Millisecond)
	}
	return ok, err
}

func (a *App) logIn(w http.ResponseWriter, r *http.Request) (any, error) {
	var in credentials
	if err := decode(r, &in); err != nil {
		return nil, err
	}
	name, err := checkUsername(in.Username)
	if err != nil {
		return nil, err
	}
	ok, err := a.tryPassword(r.Context(), name, in.Password)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, &httpError{http.StatusUnauthorized, "wrong_password", "Wrong username or password."}
	}
	return nil, a.openSession(w, r, name)
}

func (a *App) logOut(w http.ResponseWriter, r *http.Request) (any, error) {
	if c, err := r.Cookie(sessionCookie); err == nil {
		if err := a.store.DeleteSession(c.Value); err != nil {
			return nil, err
		}
	}
	setCookie(w, r, "", -1)
	return nil, nil
}

// changePassword logs the user out of their other browsers.
func (a *App) changePassword(w http.ResponseWriter, r *http.Request) (any, error) {
	var in struct {
		Current string `json:"current"`
		New     string `json:"new"`
	}
	if err := decode(r, &in); err != nil {
		return nil, err
	}
	ok, err := a.tryPassword(r.Context(), username(r), in.Current)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, invalid("The current password is wrong.")
	}
	hash, err := newPasswordHash(in.New)
	if err != nil {
		return nil, err
	}
	if err := a.store.SetPassword(username(r), hash); err != nil {
		return nil, err
	}
	return nil, a.openSession(w, r, username(r))
}

func (a *App) addUser(_ http.ResponseWriter, r *http.Request) (any, error) {
	name, hash, err := newUser(r)
	if err != nil {
		return nil, err
	}
	created, err := a.store.CreateUser(name, hash, false)
	if err == nil && !created {
		err = invalid("%s already exists.", name)
	}
	return nil, err
}

func (a *App) deleteUser(_ http.ResponseWriter, r *http.Request) (any, error) {
	if r.PathValue("name") == username(r) {
		return nil, invalid("You cannot remove yourself. Someone else can.")
	}
	return nil, a.store.DeleteUser(r.PathValue("name"))
}

func (a *App) listUsers(http.ResponseWriter, *http.Request) (any, error) { return a.store.Users() }
