package main

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"net/http"
	"strings"
	"sync"
	"time"
)

const passwordIterations = 600000

func token() string {
	var b [32]byte
	if _, e := rand.Read(b[:]); e != nil {
		panic("Cryptographic randomness unavailable")
	}
	return hex.EncodeToString(b[:])
}

func passwordDigest(password string, salt []byte, iterations int) []byte {
	mac := hmac.New(sha256.New, []byte(password))
	mac.Write(salt)
	mac.Write([]byte{0, 0, 0, 1})
	u := mac.Sum(nil)
	out := append([]byte(nil), u...)
	for i := 1; i < iterations; i++ {
		mac.Reset()
		mac.Write(u)
		u = mac.Sum(u[:0])
		for j := range out {
			out[j] ^= u[j]
		}
	}
	return out
}

func setPassword(c *Config, password string) {
	c.PasswordSalt = token()
	salt, _ := hex.DecodeString(c.PasswordSalt)
	c.PasswordHash = hex.EncodeToString(passwordDigest(password, salt, passwordIterations))
}

func verifyPassword(c Config, password string) bool {
	if len(password) > 1024 {
		return false
	}
	salt, e := hex.DecodeString(c.PasswordSalt)
	if e != nil {
		return false
	}
	expected, e := hex.DecodeString(c.PasswordHash)
	if e != nil {
		return false
	}
	return subtle.ConstantTimeCompare(passwordDigest(password, salt, passwordIterations), expected) == 1
}

type Session struct {
	CSRF    string
	Expires time.Time
}

func secureRequest(r *http.Request) bool {
	return r.TLS != nil || strings.EqualFold(strings.TrimSpace(r.Header.Get("X-Forwarded-Proto")), "https")
}

func cookie(w http.ResponseWriter, r *http.Request, name, value string, seconds int) {
	http.SetCookie(w, &http.Cookie{Name: name, Value: value, Path: "/", MaxAge: seconds, HttpOnly: true, Secure: secureRequest(r), SameSite: http.SameSiteLaxMode})
}

func (a *App) newSession(w http.ResponseWriter, r *http.Request) {
	a.mu.Lock()
	defer a.mu.Unlock()
	now := time.Now()
	for k, s := range a.sessions {
		if now.After(s.Expires) {
			delete(a.sessions, k)
		}
	}
	id := token()
	a.sessions[id] = Session{CSRF: token(), Expires: now.Add(24 * time.Hour)}
	cookie(w, r, "sat_session", id, 86400)
}

func (a *App) session(r *http.Request) (Session, bool) {
	c, e := r.Cookie("sat_session")
	if e != nil {
		return Session{}, false
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	s, ok := a.sessions[c.Value]
	if ok && time.Now().After(s.Expires) {
		delete(a.sessions, c.Value)
		ok = false
	}
	return s, ok
}

func formToken(w http.ResponseWriter, r *http.Request) string {
	t := token()
	cookie(w, r, "sat_form", t, 1800)
	return t
}

func validFormToken(r *http.Request) bool {
	c, e := r.Cookie("sat_form")
	return e == nil && len(c.Value) == 64 && subtle.ConstantTimeCompare([]byte(c.Value), []byte(r.FormValue("csrf"))) == 1
}

type requestLimit struct {
	mu       sync.Mutex
	window   time.Time
	attempts int
}

func (l *requestLimit) allow() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := time.Now()
	if now.Sub(l.window) > time.Minute {
		l.window = now
		l.attempts = 0
	}
	if l.attempts >= 8 {
		return false
	}
	l.attempts++
	return true
}
