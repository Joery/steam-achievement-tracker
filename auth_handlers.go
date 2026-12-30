package main

import (
	"context"
	"fmt"
	"log"
	"net/http"
	"strings"
	"time"
)

func (a *App) setupPage(w http.ResponseWriter, r *http.Request) {
	if a.configured() {
		http.Redirect(w, r, "/", http.StatusSeeOther)
		return
	}
	a.render(w, "login", FormPage{Title: "Set up", CSRF: formToken(w, r), Setup: true, TimeZone: "", Version: version})
}

func (a *App) setupSubmit(w http.ResponseWriter, r *http.Request) {
	a.setupMu.Lock()
	defer a.setupMu.Unlock()
	if a.configured() {
		http.Redirect(w, r, "/", http.StatusSeeOther)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 32<<10)
	if e := r.ParseForm(); e != nil || !validFormToken(r) {
		http.Error(w, "Invalid setup form", http.StatusForbidden)
		return
	}
	key := strings.TrimSpace(r.FormValue("api_key"))
	profile := strings.TrimSpace(r.FormValue("profile"))
	pw := r.FormValue("password")
	tz := strings.TrimSpace(r.FormValue("timezone"))
	fail := func(msg string) {
		csrf := formToken(w, r)
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.WriteHeader(http.StatusBadRequest)
		a.render(w, "login", FormPage{Title: "Set up", CSRF: csrf, Setup: true, Error: msg, Profile: profile, TimeZone: tz, Version: version})
	}
	if !validHex(key, 32) {
		fail("Enter a valid 32-character Steam Web API key.")
		return
	}
	if len(pw) < 12 || len(pw) > 1024 {
		fail("Use a password of at least 12 characters.")
		return
	}
	if pw != r.FormValue("confirm") {
		fail("Passwords do not match.")
		return
	}
	if _, e := time.LoadLocation(tz); e != nil {
		fail("Use a valid time zone, for example Europe/Amsterdam.")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 90*time.Second)
	defer cancel()
	id, name, e := a.steam.resolve(ctx, key, profile)
	if e != nil {
		fail(e.Error())
		return
	}
	hours := defaultSyncInterval
	c := Config{Version: configSchema, SteamID: id, SteamName: name, APIKey: key, TimeZone: tz, SyncInterval: &hours}
	owned, e := a.steam.owned(ctx, c)
	if e != nil {
		fail(e.Error())
		return
	}
	setupWarning := ""
	best := -1
	var sample OwnedGame
	for _, o := range owned {
		if o.HasStats && o.Playtime > best {
			best = o.Playtime
			sample = o
		}
	}
	if sample.AppID > 0 {
		id := fmt.Sprint(sample.AppID)
		old := Game{HasStats: true, Tracked: true}
		if _, e := a.steam.achievementStats(ctx, c, id, old, nil); e != nil {
			setupWarning = "Steam personal achievement test failed: " + e.Error()
		}
	}
	setPassword(&c, pw)
	if e = saveConfig(a.dir, &c, true); e != nil {
		log.Print(e)
		fail("Unable to save configuration. Check data volume permissions.")
		return
	}
	a.mu.Lock()
	a.config = &c
	a.mu.Unlock()
	a.newSession(w, r)
	if setupWarning != "" {
		a.mu.Lock()
		a.syncState.Message = setupWarning
		a.syncState.Warning = true
		a.syncRetryAt = time.Now().Add(syncRetryDelay)
		a.mu.Unlock()
		a.wakeScheduler()
		http.Redirect(w, r, "/", http.StatusSeeOther)
		return
	}
	a.startSync("")
	a.wakeScheduler()
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

func (a *App) loginPage(w http.ResponseWriter, r *http.Request) {
	if !a.configured() {
		http.Redirect(w, r, "/setup", http.StatusSeeOther)
		return
	}
	if _, ok := a.session(r); ok {
		http.Redirect(w, r, "/", http.StatusSeeOther)
		return
	}
	a.render(w, "login", FormPage{Title: "Sign in", CSRF: formToken(w, r), Version: version})
}

func (a *App) loginSubmit(w http.ResponseWriter, r *http.Request) {
	if !a.configured() {
		http.Redirect(w, r, "/setup", http.StatusSeeOther)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 32<<10)
	if e := r.ParseForm(); e != nil || !validFormToken(r) {
		http.Error(w, "Invalid form", http.StatusForbidden)
		return
	}
	if !a.loginLimit.allow() {
		w.Header().Set("Retry-After", "60")
		http.Error(w, "Too many login attempts. Try again in a minute.", http.StatusTooManyRequests)
		return
	}
	a.mu.Lock()
	c := *a.config
	a.mu.Unlock()
	if !verifyPassword(c, r.FormValue("password")) {
		csrf := formToken(w, r)
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.WriteHeader(http.StatusUnauthorized)
		a.render(w, "login", FormPage{Title: "Sign in", Error: "Incorrect password.", CSRF: csrf, Version: version})
		return
	}
	a.newSession(w, r)
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

func (a *App) logout(w http.ResponseWriter, r *http.Request, s Session) {
	if c, e := r.Cookie("sat_session"); e == nil {
		a.mu.Lock()
		delete(a.sessions, c.Value)
		a.mu.Unlock()
	}
	cookie(w, r, "sat_session", "", -1)
	http.Redirect(w, r, "/login", http.StatusSeeOther)
}
