package main

import (
	"net/http"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

type SetRow struct {
	AchievementSet
	Date string
}

type GameRow struct {
	Game
	SortDate                                        string
	SetRows                                         []SetRow
	ID, Date, StatusLabel, StatusClass, SteamStatus string
	Percentage                                      int
	HasIcon                                         bool
	SteamStatusClass, CompletedSets                 string
}

type SuggestionGroup struct {
	Title string
	Rows  []GameRow
}

type Dashboard struct {
	Update                                               UpdateInfo
	AllRows                                              []GameRow
	HiddenCount                                          int
	SuggestionGroups                                     []SuggestionGroup
	CSRF, SteamID, SteamName, Version, LastSync, Message string
	Rows                                                 []GameRow
	Years                                                []YearStat
	Undated, YearGames, YearExtraSets                    int
	Completed, Recomplete, InProgress, Unknown           int
	Sync                                                 SyncState
	AvatarHash                                           string
	HasAvatar                                            bool
	NextSync                                             string
}

func (a *App) dashboard(w http.ResponseWriter, r *http.Request, s Session) {
	a.mu.Lock()
	c := *a.config
	db := Database{Version: databaseSchema, Games: map[string]Game{}, LastSync: a.db.LastSync, AccountCreated: a.db.AccountCreated, AvatarHash: a.db.AvatarHash}
	for id, g := range a.db.Games {
		db.Games[id] = g
	}
	state := a.syncSnapshotLocked()
	tz, e := time.LoadLocation(c.TimeZone)
	if e != nil {
		tz = time.UTC
	}
	nextSync := a.nextSyncDisplayLocked(tz, time.Now())
	a.mu.Unlock()
	d := Dashboard{CSRF: s.CSRF, SteamID: c.SteamID, SteamName: c.SteamName, Version: version, LastSync: displayTime(db.LastSync, tz), NextSync: nextSync, Sync: state, AvatarHash: db.AvatarHash, HasAvatar: validCachedIcon(filepath.Join(a.dir, "avatar.jpg")), Message: r.URL.Query().Get("message")}
	d.Years, d.Undated, d.YearGames, d.YearExtraSets = annualStatsWithYears(db, tz, time.Now())
	var hiddenRows, suggestions []GameRow
	for id, g := range db.Games {
		if !g.Hidden && !g.Tracked {
			if g.HasTotal() && g.GameTotal > 0 {
				suggestions = append(suggestions, GameRow{Game: g, ID: id, Percentage: g.Percent()})
			}
			continue
		}
		status := g.Status()
		cl := "secondary"
		switch status {
		case "Completed":
			cl = "success"
		case "Recomplete":
			cl = "warning"
		case "In progress":
			cl = "primary"
		}
		steamStatus, steamClass := "Unknown", "unknown"
		official, completedSets := g.OfficialStatus()
		if official != nil {
			if *official {
				steamStatus, steamClass = "Completed", "complete"
			} else {
				steamStatus, steamClass = "Incomplete", "incomplete"
			}
		}
		if len(g.Sets) < 2 {
			completedSets = ""
		}
		row := GameRow{Game: g, ID: id, Date: displayDate(g.LastAchievement, tz), SortDate: formatDate(g.LastAchievement, tz), StatusLabel: status, StatusClass: cl, SteamStatus: steamStatus, SteamStatusClass: steamClass, CompletedSets: completedSets, Percentage: g.Percent(), HasIcon: validAppID(id) && validCachedIcon(filepath.Join(a.dir, "icons", id+".jpg"))}
		if len(g.Sets) > 1 {
			for _, set := range g.Sets {
				row.SetRows = append(row.SetRows, SetRow{set, displayDate(set.LastCompleted, tz)})
			}
		}
		if g.Hidden {
			hiddenRows = append(hiddenRows, row)
			continue
		}
		d.Rows = append(d.Rows, row)
		switch status {
		case "Completed":
			d.Completed++
		case "Recomplete":
			d.Recomplete++
		case "In progress":
			d.InProgress++
		default:
			d.Unknown++
		}
	}
	sort.Slice(d.Rows, func(i, j int) bool { return strings.ToLower(d.Rows[i].Name) < strings.ToLower(d.Rows[j].Name) })
	sort.Slice(suggestions, func(i, j int) bool {
		x, y := suggestions[i], suggestions[j]
		if x.Known != y.Known {
			return x.Known
		}
		if x.Known && y.Known {
			a, b := int64(x.MyTotal)*int64(y.GameTotal), int64(y.MyTotal)*int64(x.GameTotal)
			if a != b {
				return a > b
			}
		}
		return strings.ToLower(suggestions[i].Name) < strings.ToLower(suggestions[j].Name)
	})
	sort.Slice(hiddenRows, func(i, j int) bool {
		return strings.ToLower(hiddenRows[i].Name) < strings.ToLower(hiddenRows[j].Name)
	})
	d.HiddenCount = len(hiddenRows)
	d.AllRows = append(append([]GameRow{}, d.Rows...), hiddenRows...)
	groups := []SuggestionGroup{{Title: "In progress"}, {Title: "Not started"}, {Title: "Achievement data unavailable"}}
	for _, row := range suggestions {
		n := 0
		if !row.Known {
			n = 2
		} else if row.MyTotal == 0 {
			n = 1
		}
		groups[n].Rows = append(groups[n].Rows, row)
	}
	for _, g := range groups {
		if len(g.Rows) > 0 {
			d.SuggestionGroups = append(d.SuggestionGroups, g)
		}
	}
	a.render(w, "dashboard", d)
}
