package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"path/filepath"
	"strings"
	"time"
	"unicode"
)

type Diagnostic struct {
	Name, Result, Detail string
	OK, Optional         bool
}

type DiagnosticReport struct {
	Title, Message, Tone string
	Details              []Diagnostic
}

func diagnosticDiscoverySource(source string, exists bool) string {
	if !exists {
		return "Direct App ID"
	}
	label := []rune(strings.TrimSpace(source))
	if len(label) == 0 {
		return "Existing local record (source unknown)"
	}
	label[0] = unicode.ToUpper(label[0])
	return string(label)
}

func diagnosticFailure(name string, err error, key string) Diagnostic {
	row := Diagnostic{Name: name, Result: "No usable achievement data"}
	if err == nil {
		return row
	}
	row.Detail = safeDetail(err.Error(), key)
	var se *steamError
	if errors.As(err, &se) {
		row.Result = http.StatusText(se.Code)
		var reply playerResponse
		switch {
		case json.Unmarshal([]byte(se.Detail), &reply) == nil && reply.Stats.Error != "":
			row.Result = safeDetail(reply.Stats.Error, key)
		case se.Code == http.StatusTooManyRequests:
			row.Result = "Rate limit reached"
		case se.Code == http.StatusMethodNotAllowed:
			row.Result = "Request method not supported"
		case se.Code == http.StatusUnauthorized || se.Code == http.StatusForbidden:
			row.Result = "Access denied"
		case se.Code >= http.StatusInternalServerError:
			row.Result = "Steam service unavailable"
		case row.Result == "":
			row.Result = fmt.Sprintf("Steam HTTP %d", se.Code)
		}
	} else {
		label := row.Detail
		if before, after, ok := strings.Cut(label, ": "); ok && strings.HasPrefix(before, "Get") {
			label = after
		}
		label = strings.TrimSuffix(label, " (Personal data unavailable)")
		if strings.Contains(strings.ToLower(label), "mismatch") {
			label = "Achievement data mismatch"
		}
		if label != "" {
			row.Result = label
		}
	}
	if len([]rune(row.Result)) > 85 {
		row.Result = "Steam request failed"
	}
	if row.Detail == row.Result {
		row.Detail = ""
	}
	return row
}

func (a *App) diagnose(ctx context.Context, c Config, id string) *DiagnosticReport {
	report := &DiagnosticReport{}
	finish := func(tone, title, message string) *DiagnosticReport {
		report.Tone, report.Title, report.Message = tone, title, message
		return report
	}
	add := func(name, value string, ok, optional bool) {
		report.Details = append(report.Details, Diagnostic{Name: name, Result: safeDetail(value, c.APIKey), OK: ok, Optional: optional})
	}
	failure := func(name string, err error) {
		report.Details = append(report.Details, diagnosticFailure(name, err, c.APIKey))
	}
	if c.APIKey == "" {
		add("Steam connection", credentialNotice, false, false)
		return finish("error", "Steam API key required", credentialNotice)
	}
	_, name, err := a.steam.resolve(ctx, c.APIKey, c.SteamID)
	if err != nil {
		failure("Account", err)
		return finish("error", "Could not connect to Steam", "Check your API key and Steam account, then try again.")
	}
	add("Account", name, true, false)
	owned, err := a.steam.owned(ctx, c)
	if err != nil {
		failure("Library", err)
		if validAppID(id) {
			a.mu.Lock()
			game, exists := a.db.Games[id]
			a.mu.Unlock()
			if placeholderName(game.Name, id) {
				game.Name = "App " + id
			}
			add("Test game", game.Name, true, false)
			add("Test App ID", id, true, false)
			add("Discovery source", diagnosticDiscoverySource(game.Discovery, exists), true, true)
			add("In Steam library", "Unknown", false, true)
		}
		return finish("error", "Library unavailable", "Check that your API key has access to this account.")
	}
	add("Library", groupedNumber(len(owned))+" games", true, false)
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
		add("Personal progress", "No suitable game found", false, true)
		return finish("warning", "Library accessible", "Enter the App ID of a game with achievements to test personal progress.")
	}
	a.mu.Lock()
	old, exists := a.db.Games[id]
	a.mu.Unlock()
	listed := "Not listed"
	for _, app := range owned {
		if fmt.Sprint(app.AppID) == id {
			listed = "Yes"
			old.HasStats = app.HasStats
			old.Playtime = app.Playtime
			if !old.NameOverride && !placeholderName(app.Name, id) {
				old.Name = app.Name
			}
			break
		}
	}
	batch, _ := a.steam.achievementProgress(ctx, c, []string{id})
	var hint *AchievementProgress
	if p, ok := batch[id]; ok {
		hint = &p
	}
	check := a.steam.checkAchievements(ctx, c, id, old, hint)
	game := check.Game
	if placeholderName(game.Name, id) {
		game.Name = "App " + id
	}
	add("Test game", game.Name, true, false)
	add("Test App ID", id, true, false)
	add("Discovery source", diagnosticDiscoverySource(old.Discovery, exists), true, true)
	add("In Steam library", listed, true, false)
	iconOK := validCachedIcon(filepath.Join(a.dir, "icons", id+".jpg"))
	icon := "Not cached"
	if iconOK {
		icon = "Cached"
	}
	if old.IconError != "" {
		icon += " · Last refresh failed: " + old.IconError
	}
	add("Game icon", icon, iconOK && old.IconError == "", true)
	primary := check.primaryErr == nil
	if primary {
		add("Primary provider", "Available", true, false)
		add("Fallback", "Skipped", false, true)
	} else {
		failure("Primary provider", check.primaryErr)
		if check.fallbackErr != nil {
			failure("Fallback", check.fallbackErr)
		} else {
			add("Fallback", "Available", true, false)
		}
	}
	switch {
	case game.Availability == unreleased:
		return finish("info", "Game not released yet", "Achievements are not yet available.")
	case game.Availability == appUnavailable:
		return finish("info", "Application unavailable", "Steam does not currently provide achievements for this app.")
	case check.err != nil || !game.Known:
		add("Personal progress", "Unavailable", false, false)
		if forbidden(check.primaryErr) && forbidden(check.fallbackErr) {
			return finish("error", "Steam access denied", "Steam denied access to achievements for this game.")
		}
		return finish("warning", "Achievements unavailable", "Could not verify achievements for this game.")
	case game.GameTotal == 0:
		add("Achievements", "None", true, false)
		return finish("success", "No achievements", "This game does not have achievements.")
	}
	add("Personal progress", fmt.Sprintf("%d / %d", game.MyTotal, game.GameTotal), true, false)
	dates := "No dated unlock returned"
	if game.MyTotal == 0 {
		dates = "No achievements unlocked yet"
	} else if game.LastAchievement != "" {
		dates = "Unlock timestamp available"
	}
	add("Unlock dates", dates, game.LastAchievement != "" || game.MyTotal == 0, true)
	sets := "Unavailable"
	if primary && len(game.Sets) > 0 {
		sets = fmt.Sprintf("%d verified", len(game.Sets))
	}
	add("Achievement sets", sets, primary && len(game.Sets) > 0, true)
	official, _ := game.OfficialStatus()
	status := "Unavailable"
	if primary && official != nil {
		status = "Incomplete"
		if *official {
			status = "Completed"
		}
	}
	add("Steam status", status, primary && official != nil, true)
	if !primary {
		return finish("warning", "Connected using fallback", "Personal progress is accessible. Achievement sets and Steam status may be unavailable.")
	}
	return finish("success", "Connected to Steam", "Library and achievements accessible.")
}

func (a *App) diagnostics(w http.ResponseWriter, r *http.Request, s Session) {
	id := strings.TrimSpace(r.FormValue("id"))
	if id != "" && !validAppID(id) {
		http.Error(w, "Invalid App ID", http.StatusBadRequest)
		return
	}
	if !a.diagnosticLimit.allow() {
		http.Error(w, "Too many requests", http.StatusTooManyRequests)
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
