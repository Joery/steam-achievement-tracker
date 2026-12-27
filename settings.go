package main

import (
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"
)

func (a *App) settingsPage(w http.ResponseWriter, r *http.Request, s Session) {
	a.mu.Lock()
	c := *a.config
	a.mu.Unlock()
	id := r.URL.Query().Get("test_id")
	if !validAppID(id) {
		id = ""
	}
	a.render(w, "login", FormPage{Title: "Settings", Settings: true, CSRF: s.CSRF, TestID: id, TimeZone: c.TimeZone, SteamName: c.SteamName, SteamID: c.SteamID, Version: version})
}

func (a *App) settingsSubmit(w http.ResponseWriter, r *http.Request, s Session) {
	a.setupMu.Lock()
	defer a.setupMu.Unlock()
	a.mu.Lock()
	c := *a.config
	a.mu.Unlock()
	fail := func(msg string) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.WriteHeader(400)
		a.render(w, "login", FormPage{Title: "Settings", Settings: true, CSRF: s.CSRF, Error: msg, TimeZone: c.TimeZone, SteamName: c.SteamName, SteamID: c.SteamID, Version: version})
	}
	if !a.rateLimitLogin() {
		http.Error(w, "Too many attempts. Try again in a minute.", 429)
		return
	}
	if !verifyPassword(c, r.FormValue("current_password")) {
		fail("Current password is incorrect.")
		return
	}
	tz := strings.TrimSpace(r.FormValue("timezone"))
	if _, e := time.LoadLocation(tz); e != nil {
		fail("Invalid time zone.")
		return
	}
	c.TimeZone = tz
	if raw := r.FormValue("sync_interval_hours"); raw != "" {
		hours, err := strconv.Atoi(raw)
		if err != nil || !validSyncInterval(hours) {
			fail("Invalid sync interval.")
			return
		}
		c.SyncInterval = &hours
	}
	key := strings.TrimSpace(r.FormValue("api_key"))
	if key != "" {
		if !validHex(key, 32) {
			fail("Invalid API key format.")
			return
		}
		c.APIKey = key
		if _, e := a.steam.owned(r.Context(), c); e != nil {
			fail(e.Error())
			return
		}
	}
	if c.APIKey == "" {
		fail("Enter a Steam Web API key to restore sync.")
		return
	}
	changed := false
	if pw := r.FormValue("password"); pw != "" {
		if len(pw) < 12 || len(pw) > 1024 || pw != r.FormValue("confirm") {
			fail("Use matching passwords of at least 12 characters.")
			return
		}
		setPassword(&c, pw)
		changed = true
	}
	a.mu.Lock()
	c.SteamName = a.config.SteamName
	recovering := a.config.APIKey == ""
	if e := saveConfig(a.dir, &c, key != ""); e != nil {
		a.mu.Unlock()
		fail("Could not save settings.")
		return
	}
	a.config = &c
	if recovering {
		a.syncState.Message = a.db.LastSummary
		a.syncState.Warning = strings.Contains(a.db.LastSummary, "errors") || strings.Contains(a.db.LastSummary, "warnings") || strings.Contains(a.db.LastSummary, "failed") || strings.Contains(a.db.LastSummary, "paused")
	}
	a.syncRetryAt = time.Time{}
	if changed {
		a.sessions = map[string]Session{}
	}
	a.mu.Unlock()
	if changed {
		a.newSession(w, r)
	}
	a.wakeScheduler()
	http.Redirect(w, r, "/", 303)
}

type IntervalOption struct {
	Hours    int
	Label    string
	Selected bool
}

func (f FormPage) Intervals() []IntervalOption {
	out := []IntervalOption{}
	for _, hours := range []int{1, 2, 4, 8, 12, 24, 48, 0} {
		label := fmt.Sprintf("Every %d hours", hours)
		if hours == 1 {
			label = "Every hour"
		}
		if hours == defaultSyncInterval {
			label += " (default)"
		}
		if hours == 0 {
			label = "Disabled"
		}
		out = append(out, IntervalOption{hours, label, hours == f.SyncInterval})
	}
	return out
}
