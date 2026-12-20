package main

import (
	"context"
	"fmt"
	"net/http"
	"path/filepath"
	"strings"
	"time"
)

type Diagnostic struct {
	Name, Result string
	OK           bool
	Optional     bool
}

func (a *App) diagnose(ctx context.Context, c Config, id string) []Diagnostic {
	if c.APIKey == "" {
		return []Diagnostic{{Name: "Steam connection", Result: credentialNotice}}
	}
	out := []Diagnostic{}
	add := func(name, result string, ok bool) { out = append(out, Diagnostic{Name: name, Result: result, OK: ok}) }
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
	a.mu.Lock()
	old, exists := a.db.Games[id]
	a.mu.Unlock()
	if exists && old.Discovery != "" {
		add("Discovery source", old.Discovery, true)
	} else if !exists {
		add("Discovery source", "Direct App ID", true)
	} else {
		add("Discovery source", "Existing local record (source unknown)", true)
	}
	iconResult := "Not cached"
	iconOK := validCachedIcon(filepath.Join(a.dir, "icons", id+".jpg"))
	if iconOK {
		iconResult = "Icon cached"
	} else if old.IconError != "" {
		iconResult = old.IconError
	} else if validHex(old.IconHash, 40) {
		iconResult = "Icon hash available, not cached"
	} else if _, err := a.steam.storeIconHash(ctx, id); err == nil {
		iconResult = "Community icon hash available, not cached"
	} else {
		iconResult = err.Error()
	}
	out = append(out, Diagnostic{Name: "Library icon", Result: iconResult, OK: iconOK, Optional: !iconOK})

	old.HasStats = true
	old.Tracked = true
	batch, be := a.steam.achievementProgress(ctx, c, []string{id})
	var hint *AchievementProgress
	if p, ok := batch[id]; ok {
		hint = &p
		add("Batch GetAchievementsProgress", fmt.Sprintf("%d/%d (advisory)", p.Unlocked, p.Total), true)
	} else if be != nil {
		out = append(out, Diagnostic{Name: "Batch progress (optional)", Result: be.Error(), Optional: true})
	} else {
		out = append(out, Diagnostic{Name: "Batch progress (optional)", Result: "No record returned", Optional: true})
	}
	modern, me := a.steam.modernAchievementStats(ctx, c, id, old, hint)
	if me != nil {
		add("Primary GetUserAchievements", me.Error(), false)
	} else {
		add("Primary GetUserAchievements", fmt.Sprintf("%d/%d achievements · %d sets", modern.MyTotal, modern.GameTotal, len(modern.Sets)), modern.Known && modern.GameTotal > 0)
	}
	modernOK := me == nil && modern.Known && modern.GameTotal > 0
	var fallback Game
	fallbackOK := false
	if modernOK {
		out = append(out, Diagnostic{Name: "Fallback GetPlayerAchievements", Result: "Not needed: Primary API succeeded", Optional: true})
	} else {
		var fallbackErr error
		fallback, fallbackErr = a.steam.fallbackAchievementStats(ctx, c, id, old)
		if fallbackErr == nil && fallback.MyTotal == 0 && ((hint != nil && hint.Unlocked > 0) || (old.HasUnlocked() && old.MyTotal > 0)) {
			fallbackErr = fmt.Errorf("Zero would contradict known unlocks")
		}
		fallbackOK = fallbackErr == nil && fallback.Known && fallback.GameTotal > 0
		if fallbackErr != nil {
			add("Fallback GetPlayerAchievements", fallbackErr.Error(), false)
		} else {
			add("Fallback GetPlayerAchievements", fmt.Sprintf("%d/%d achievements", fallback.MyTotal, fallback.GameTotal), fallbackOK)
		}
	}
	if modernOK || fallbackOK {
		g := fallback
		if modernOK {
			g = modern
		}
		msg := "No dated unlock returned"
		if g.MyTotal == 0 {
			msg = "No achievements unlocked yet"
		}
		if g.LastAchievement != "" {
			msg = "Unlock timestamp available"
		}
		add("Unlock dates", msg, g.LastAchievement != "" || g.MyTotal == 0)
		add("Achievement sets", fmt.Sprintf("%d validated groups", len(g.Sets)), modernOK && len(g.Sets) > 0)
		official, _ := g.OfficialStatus()
		status := "Not available"
		if modernOK && official != nil {
			status = "Incomplete"
			if *official {
				status = "Completed"
			}
		}
		add("Steam completion status", status, modernOK && official != nil)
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
