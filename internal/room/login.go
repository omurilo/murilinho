package room

import (
	"crypto/pbkdf2"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"fmt"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"murilinho/internal/base"
	"murilinho/internal/store"
)

// Any program of this machine reaches the panel, the engine included. Without a
// login, the engine could write as the owner and approve its own action. Only a
// derivation of the password is kept, so reading the database does not open the
// conversation.
const (
	passwordKey = "room_password"
	passwordMin = 10
	rounds      = 600_000
	sessionTime = 7 * 24 * time.Hour
)

func derive(password string, salt []byte, n int) ([]byte, error) {
	return pbkdf2.Key(sha256.New, password, salt, n, 32)
}

// SetPassword replaces the password and ends every session.
func SetPassword(db *sql.DB, password string) error {
	if n := utf8.RuneCountInString(password); n < passwordMin || n > 200 {
		return Refused(fmt.Sprintf("Use uma senha de %d a 200 caracteres.", passwordMin))
	}
	salt := []byte(base.Random())
	key, err := derive(password, salt, rounds)
	if err != nil {
		return err
	}
	value := strings.Join([]string{strconv.Itoa(rounds), base64.StdEncoding.EncodeToString(salt), base64.StdEncoding.EncodeToString(key)}, "$")
	return store.Tx(db, func(tx *sql.Tx) error {
		if _, err := tx.Exec("INSERT OR REPLACE INTO config(key,value) VALUES(?,?)", passwordKey, value); err != nil {
			return err
		}
		_, err := tx.Exec("DELETE FROM room_sessions")
		return err
	})
}

// HasPassword reports whether the login is ready.
func HasPassword(q store.Query) bool {
	var v string
	return q.QueryRow("SELECT value FROM config WHERE key=?", passwordKey).Scan(&v) == nil && v != ""
}

// Check compares the password. After eight mistakes in a minute it stops
// answering, even to the right one.
func (r *Room) Check(password string) error {
	r.door.Lock()
	defer r.door.Unlock()
	now := time.Now()
	for len(r.fails) > 0 && now.Sub(r.fails[0]) > time.Minute {
		r.fails = r.fails[1:]
	}
	if len(r.fails) >= 8 {
		return Refused("Muitas tentativas. Aguarde um minuto.")
	}
	var v string
	if err := r.db.QueryRow("SELECT value FROM config WHERE key=?", passwordKey).Scan(&v); err != nil {
		return Refused("Crie a senha no terminal do computador: murilinho panel password.")
	}
	part := strings.Split(v, "$")
	wrong := func() error {
		r.fails = append(r.fails, now)
		return Refused("Senha incorreta.")
	}
	if len(part) != 3 || utf8.RuneCountInString(password) > 200 {
		return wrong()
	}
	n, err := strconv.Atoi(part[0])
	salt, err2 := base64.StdEncoding.DecodeString(part[1])
	if err != nil || err2 != nil || n < 1 {
		return wrong()
	}
	key, err := derive(password, salt, n)
	if err != nil || !base.Equal(base64.StdEncoding.EncodeToString(key), part[2]) {
		return wrong()
	}
	return nil
}

func digest(token string) string { return fmt.Sprintf("%x", sha256.Sum256([]byte(token))) }

// Login checks the password and opens a session.
func (r *Room) Login(password string) (string, error) {
	if err := r.Check(password); err != nil {
		return "", err
	}
	token := base.Random()
	return token, store.Tx(r.db, func(tx *sql.Tx) error {
		if _, err := tx.Exec("DELETE FROM room_sessions WHERE expires<?", store.Now()); err != nil {
			return err
		}
		_, err := tx.Exec("INSERT INTO room_sessions VALUES(?,?)", digest(token), store.Now()+sessionTime.Seconds())
		return err
	})
}

// Open reports a session still in force.
func (r *Room) Open(token string) bool {
	var ok bool
	return token != "" && r.db.QueryRow("SELECT EXISTS(SELECT 1 FROM room_sessions WHERE digest=? AND expires>?)", digest(token), store.Now()).Scan(&ok) == nil && ok
}

// Logout ends a session.
func (r *Room) Logout(token string) error {
	_, err := r.db.Exec("DELETE FROM room_sessions WHERE digest=?", digest(token))
	return err
}

// SessionTime is how long a browser stays logged in.
func SessionTime() time.Duration { return sessionTime }

// Ready reports whether there is a password to log in with.
func (r *Room) Ready() bool { return HasPassword(r.reads) }
