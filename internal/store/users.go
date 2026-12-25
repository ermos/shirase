package store

import (
	"crypto/rand"
	"database/sql"
	"errors"
	"time"
)

// User is someone who can use the dashboard. All have the same rights.
type User struct {
	Name      string    `json:"name"`
	CreatedAt time.Time `json:"created_at"`
}

func (s *Store) Users() ([]User, error) {
	return query(s, func(r *sql.Rows, u *User) error { return r.Scan(&u.Name, &u.CreatedAt) },
		"SELECT name, created_at FROM users ORDER BY name")
}

func (s *Store) HasUsers() (bool, error) {
	var ok bool
	err := s.db.QueryRow("SELECT EXISTS (SELECT 1 FROM users)").Scan(&ok)
	return ok, err
}

// Password returns the hash of the password of a user.
func (s *Store) Password(user string) (string, error) {
	var hash string
	err := s.db.QueryRow("SELECT password FROM users WHERE name = $1", user).Scan(&hash)
	return hash, notFound(err)
}

// lockUsers makes the decisions that depend on the number of users one by one.
func lockUsers(tx *sql.Tx) error {
	_, err := tx.Exec("LOCK TABLE users IN SHARE ROW EXCLUSIVE MODE")
	return err
}

// CreateUser tells whether it did: not if the name is taken or, for the first
// user, if there is already one.
func (s *Store) CreateUser(name, hash string, first bool) (bool, error) {
	var created bool
	err := s.tx(func(tx *sql.Tx) error {
		if err := lockUsers(tx); err != nil {
			return err
		}
		res, err := tx.Exec(`INSERT INTO users (name, password) SELECT $1, $2
			WHERE NOT $3 OR NOT EXISTS (SELECT 1 FROM users) ON CONFLICT DO NOTHING`, name, hash, first)
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		created = n == 1
		return err
	})
	return created, err
}

// SetPassword creates the user if needed, and logs them out everywhere.
func (s *Store) SetPassword(name, hash string) error {
	return s.tx(func(tx *sql.Tx) error {
		_, err := tx.Exec(`INSERT INTO users (name, password) VALUES ($1, $2)
			ON CONFLICT (name) DO UPDATE SET password = excluded.password`, name, hash)
		if err != nil {
			return err
		}
		_, err = tx.Exec("DELETE FROM sessions WHERE user_name = $1", name)
		return err
	})
}

// DeleteUser logs them out too. It keeps the last one: without any user, the
// next visitor would own the dashboard.
func (s *Store) DeleteUser(name string) error {
	return s.tx(func(tx *sql.Tx) error {
		if err := lockUsers(tx); err != nil {
			return err
		}
		res, err := tx.Exec("DELETE FROM users WHERE name = $1 AND (SELECT count(*) FROM users) > 1", name)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return ErrNotFound
		}
		return nil
	})
}

// Sessions

func (s *Store) CreateSession(user string, ttl time.Duration) (string, error) {
	token := rand.Text()
	return token, s.exec("INSERT INTO sessions (hash, user_name, expires_at) VALUES ($1, $2, $3)", Hash(token), user, time.Now().Add(ttl))
}

// SessionUser returns who opened the session, or nothing if it is not valid.
func (s *Store) SessionUser(token string) (string, error) {
	var user string
	err := s.db.QueryRow("SELECT user_name FROM sessions WHERE hash = $1 AND expires_at > now()", Hash(token)).Scan(&user)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return user, err
}

func (s *Store) DeleteSession(token string) error {
	return s.exec("DELETE FROM sessions WHERE hash = $1", Hash(token))
}

func (s *Store) PurgeSessions() error { return s.exec("DELETE FROM sessions WHERE expires_at < now()") }
