// Package base has the small helpers that every area uses. Nothing here knows
// about Slack, jobs or engines.
package base

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
)

// Exists reports whether something is at the path.
func Exists(path string) bool { _, err := os.Stat(path); return err == nil }

// NotifyStop sends the signals that ask the program to end.
func NotifyStop(c chan<- os.Signal) {
	signal.Notify(c, os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
}

// Random makes a secret for one session of a page.
func Random() string {
	var b [32]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic("gerador de aleatoriedade indisponível")
	}
	return base64.RawURLEncoding.EncodeToString(b[:])
}

// Equal compares two secrets without telling where they differ.
func Equal(a, b string) bool {
	return a != "" && b != "" && subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1
}

// Reply answers a page with JSON.
func Reply(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// Sensitive matches text that looks like a credential.
var Sensitive = regexp.MustCompile("(?i)(xox[baprs]-|xapp-|sk-[a-z0-9]|bearer[[:space:]]|(?:token|secret|senha|password|api[_ -]?key|authorization|x-[a-z0-9-]+-auth)[[:space:]]*[=:][[:space:]]*[^[:space:]]+|eyJ[A-Za-z0-9_-]+[.][A-Za-z0-9_-]+[.]|-----BEGIN .*PRIVATE KEY|[a-z0-9_+/=-]{48,})")

// SafeText cuts a text to n letters, and hides it when it may have a credential.
func SafeText(s string, n int) string {
	if Sensitive.MatchString(s) {
		return "[conteúdo sensível omitido]"
	}
	s = strings.TrimSpace(s)
	r := []rune(s)
	if len(r) > n {
		return string(r[:n])
	}
	return s
}

// In reports whether s is one of the others.
func In(s string, a ...string) bool {
	for _, k := range a {
		if s == k {
			return true
		}
	}
	return false
}

// Clip cuts a text to n letters.
func Clip(t string, n int) string {
	r := []rune(t)
	if len(r) > n {
		return string(r[:n])
	}
	return t
}

// Save replaces a file at once, so that nobody reads half of it.
func Save(path string, v any) error {
	var data []byte
	var err error
	if str, ok := v.(string); ok {
		data = []byte(str)
	} else {
		data, err = json.Marshal(v)
		if err != nil {
			return err
		}
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".watch-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if _, err = f.Write(data); err == nil {
		err = f.Sync()
	}
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}
