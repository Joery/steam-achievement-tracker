package main

import (
	"context"
	"net/http"
	"strings"
	"time"
)

func (a *App) track(w http.ResponseWriter, r *http.Request, s Session) {
	id := strings.TrimSpace(r.FormValue("id"))
	if !validAppID(id) {
		http.Error(w, "Invalid Steam App ID", http.StatusBadRequest)
		return
	}
	a.mu.Lock()
	g := a.db.Games[id]
	if g.Name == "" {
		g.Name = "App " + id
	}
	g.Tracked = true
	if g.Discovery == "" {
		g.Discovery = "manual"
	}
	if g.Hidden {
		a.mu.Unlock()
		http.Redirect(w, r, "/?message=Game+is+hidden.+Unhide+it+from+the+Hidden+tab.", http.StatusSeeOther)
		return
	}
	if name := strings.TrimSpace(r.FormValue("name")); name != "" {
		if len([]rune(name)) > 250 {
			a.mu.Unlock()
			http.Error(w, "Game name is too long", http.StatusBadRequest)
			return
		}
		g.Name = name
		g.NameOverride = true
	}
	e := a.saveGamesLocked(map[string]Game{id: g})
	a.mu.Unlock()
	if e != nil {
		http.Error(w, "Could not save tracking list", http.StatusInternalServerError)
		return
	}
	if !a.startSync(id) {
		a.queueIcon(id, false)
	}
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

func (a *App) renameGame(w http.ResponseWriter, r *http.Request, s Session) {
	id := strings.TrimSpace(r.FormValue("id"))
	name := strings.TrimSpace(r.FormValue("name"))
	if !validAppID(id) || len([]rune(name)) > 250 {
		http.Error(w, "Invalid App ID or game name", http.StatusBadRequest)
		return
	}
	a.mu.Lock()
	g, exists := a.db.Games[id]
	if !exists {
		a.mu.Unlock()
		http.NotFound(w, r)
		return
	}
	if name == "" {
		view := ""
		if g.Hidden {
			view = "&view=hidden"
		}
		c := *a.config
		a.mu.Unlock()
		if c.APIKey == "" {
			http.Redirect(w, r, "/?message=Name+unchanged.+Restore+your+Steam+API+key+in+Settings."+view, http.StatusSeeOther)
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
		defer cancel()
		title, err := a.steam.gameName(ctx, c, id)
		if err != nil || placeholderName(title, id) {
			http.Redirect(w, r, "/?message=Name+unchanged.+Steam+title+unavailable.+Try+again+later."+view, http.StatusSeeOther)
			return
		}
		a.mu.Lock()
		current, ok := a.db.Games[id]
		if !ok || current.Name != g.Name || current.NameOverride != g.NameOverride {
			a.mu.Unlock()
			http.Redirect(w, r, "/?message=Game+name+changed+during+lookup.+Check+the+current+name."+view, http.StatusSeeOther)
			return
		}
		g = current
		g.Name, g.NameOverride = title, false
	} else {
		g.Name, g.NameOverride = name, true
	}
	err := a.saveGamesLocked(map[string]Game{id: g})
	a.mu.Unlock()
	if err != nil {
		http.Error(w, "Could not save game name", http.StatusInternalServerError)
		return
	}
	if name == "" {
		a.startSync(id)
	}
	view := ""
	if g.Hidden {
		view = "&view=hidden"
	}
	http.Redirect(w, r, "/?message=Game+name+saved"+view, http.StatusSeeOther)
}

func (a *App) hide(w http.ResponseWriter, r *http.Request, s Session) {
	id := strings.TrimSpace(r.FormValue("id"))
	if !validAppID(id) {
		http.Error(w, "Invalid App ID", http.StatusBadRequest)
		return
	}
	a.mu.Lock()
	g, ok := a.db.Games[id]
	if !ok || !g.Tracked {
		a.mu.Unlock()
		http.NotFound(w, r)
		return
	}
	g.Hidden = r.FormValue("action") != "unhide"
	e := a.saveGamesLocked(map[string]Game{id: g})
	a.mu.Unlock()
	if e != nil {
		http.Error(w, "Could not save visibility", http.StatusInternalServerError)
		return
	}
	if !g.Hidden {
		a.queueIcon(id, false)
		http.Redirect(w, r, "/?message=Game+restored", http.StatusSeeOther)
		return
	}
	http.Redirect(w, r, "/?view=hidden", http.StatusSeeOther)
}
