package main

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"time"
)

type Diagnostic struct {
	Name, Result string
	OK           bool
}

func (a *App) diagnose(ctx context.Context, c Config, id string) []Diagnostic {
	out := []Diagnostic{}
	add := func(name, result string, ok bool) { out = append(out, Diagnostic{name, result, ok}) }
	_, name, e := a.steam.resolve(ctx, c.APIKey, c.SteamID)
	if e != nil {
		add("Account", e.Error(), false)
		return out
	}
	add("Account", name, true)
	owned, e := a.steam.owned(ctx, c)
	if e != nil {
		add("Library", e.Error(), false)
		return out
	}
	add("Library", fmt.Sprintf("%d games accessible", len(owned)), true)
	if id == "" {
		best := -1
		for _, g := range owned {
			if g.HasStats && g.Playtime > best {
				best = g.Playtime
				id = fmt.Sprint(g.AppID)
			}
		}
	}
	if !validAppID(id) {
		add("Personal achievements", "Enter an App ID with achievements", false)
		return out
	}
	old := Game{HasStats: true, Tracked: true}
	modern, me := a.steam.modernStats(ctx, c, id, old)
	if me != nil {
		add("Experimental GetUserAchievements", me.Error(), false)
	} else {
		add("Experimental GetUserAchievements", fmt.Sprintf("%d/%d achievements · %d sets", modern.MyTotal, modern.GameTotal, len(modern.Sets)), modern.Known && modern.GameTotal > 0)
	}
	legacy, le := a.steam.stats(ctx, c, id, old)
	if le != nil {
		add("Legacy GetPlayerAchievements", le.Error(), false)
	} else {
		add("Legacy GetPlayerAchievements", fmt.Sprintf("%d/%d achievements", legacy.MyTotal, legacy.GameTotal), legacy.Known && legacy.GameTotal > 0)
	}
	if modern.Known && modern.GameTotal > 0 || legacy.Known && legacy.GameTotal > 0 {
		g := legacy
		if modern.Known && modern.GameTotal > 0 {
			g = modern
		}
		msg := "No dated unlock returned"
		if g.LastAchievement != "" {
			msg = "Unlock timestamp available"
		}
		add("Unlock dates", msg, g.LastAchievement != "")
		add("Achievement sets", fmt.Sprintf("%d validated groups", len(modern.Sets)), len(modern.Sets) > 0)
		add("Steam completion status", func() string {
			if modern.SteamComplete == nil {
				return "Not available"
			}
			if *modern.SteamComplete {
				return "Completed"
			}
			return "Incomplete"
		}(), modern.SteamComplete != nil)
	} else {
		add("Personal access", "Steam did not return usable personal achievements for this game. Try a known played game.", false)
	}
	return out
}

func (a *App) diagnostics(w http.ResponseWriter, r *http.Request, s Session) {
	id := strings.TrimSpace(r.FormValue("id"))
	if id != "" && !validAppID(id) {
		http.Error(w, "Invalid App ID", 400)
		return
	}
	if !a.rateLimitLogin() {
		http.Error(w, "Too many requests", 429)
		return
	}
	a.mu.Lock()
	c := *a.config
	a.mu.Unlock()
	ctx, cancel := context.WithTimeout(r.Context(), 90*time.Second)
	defer cancel()
	report := a.diagnose(ctx, c, id)
	a.render(w, "login", FormPage{Title: "Settings", Settings: true, CSRF: s.CSRF, TimeZone: c.TimeZone, SteamName: c.SteamName, SteamID: c.SteamID, Version: version, Diagnostics: report, TestID: id})
}
