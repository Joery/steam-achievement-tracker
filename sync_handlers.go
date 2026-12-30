package main

import (
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"time"
)

func (a *App) syncAPI(w http.ResponseWriter, r *http.Request, s Session) {
	a.mu.Lock()
	state := a.syncSnapshotLocked()
	tz, err := time.LoadLocation(a.config.TimeZone)
	if err != nil {
		tz = time.UTC
	}
	state.LastSync = displayTime(state.LastSync, tz)
	now := time.Now()
	state.NextSync = a.nextSyncDisplayLocked(tz, now)
	a.syncLabelsLocked(&state, tz, now)
	a.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(struct {
		SyncState
		Banner       SyncBanner `json:"banner"`
		ProgressText string     `json:"progress_text"`
	}{
		SyncState:    state,
		ProgressText: state.ProgressText(),
		Banner:       state.Banner(),
	})
}

func (a *App) refresh(w http.ResponseWriter, r *http.Request, s Session) {
	id := strings.TrimSpace(r.FormValue("id"))
	if id != "" && !validAppID(id) {
		http.Error(w, "Invalid App ID", http.StatusBadRequest)
		return
	}
	view := r.FormValue("view")
	if view == "" && id != "" {
		a.mu.Lock()
		hidden := a.db.Games[id].Hidden
		a.mu.Unlock()
		if hidden {
			view = "hidden"
		}
	}
	params := url.Values{}
	switch view {
	case "completed", "recomplete", "in-progress", "unknown", "hidden":
		params.Set("view", view)
	}
	if id != "" {
		a.queueIcon(id, true)
	}
	if !a.startSync(id) {
		a.mu.Lock()
		missing := a.config != nil && a.config.APIKey == ""
		a.mu.Unlock()
		if missing {
			http.Redirect(w, r, "/settings", http.StatusSeeOther)
			return
		}
		params.Set("message", "Sync already running")
	}
	location := "/"
	if query := params.Encode(); query != "" {
		location += "?" + query
	}
	http.Redirect(w, r, location, http.StatusSeeOther)
}
