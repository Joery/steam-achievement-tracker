package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"time"
)

type playerAchievement struct {
	Name     string `json:"apiname"`
	Achieved int    `json:"achieved"`
	Unlock   int64  `json:"unlocktime"`
}

type playerResponse struct {
	Stats struct {
		Name         string              `json:"gameName"`
		Success      bool                `json:"success"`
		Error        string              `json:"error"`
		Achievements []playerAchievement `json:"achievements"`
	} `json:"playerstats"`
}

type schemaResponse struct {
	Game *struct {
		Name  string `json:"gameName"`
		Stats struct {
			Achievements []struct {
				Name string `json:"name"`
			} `json:"achievements"`
		} `json:"availableGameStats"`
	} `json:"game"`
}

type globalResponse struct {
	Percentages *struct {
		Achievements []struct {
			Name string `json:"name"`
		} `json:"achievements"`
	} `json:"achievementpercentages"`
}

var errNoSchema = errors.New("Game schema missing")
var errNoGlobal = errors.New("Global achievement list missing")

type fallbackFailure struct {
	player, schema, global error
}

func (f *fallbackFailure) Unwrap() []error {
	var causes []error
	for _, cause := range []error{f.player, f.schema, f.global} {
		if cause != nil {
			causes = append(causes, cause)
		}
	}
	return causes
}

func (f *fallbackFailure) Error() string {
	return errors.Join(f.player, f.schema, f.global).Error()
}

func playerErrorIs(err error, status int, message string) bool {
	se, ok := err.(*steamError)
	if !ok || se.Code != status || se.Path != "/ISteamUserStats/GetPlayerAchievements/v1/" {
		return false
	}
	var reply playerResponse
	return json.Unmarshal([]byte(se.Detail), &reply) == nil && !reply.Stats.Success &&
		len(reply.Stats.Achievements) == 0 && strings.EqualFold(reply.Stats.Error, message)
}

func emptyForbidden(err error, path, body string) bool {
	se, ok := err.(*steamError)
	if !ok || se.Code != http.StatusForbidden || se.Path != path {
		return false
	}
	var compact bytes.Buffer
	return json.Compact(&compact, []byte(se.Detail)) == nil && compact.String() == body
}

func (f *fallbackFailure) emptyGlobal() bool {
	return emptyForbidden(f.global, "/ISteamUserStats/GetGlobalAchievementPercentagesForApp/v2/", "{}")
}

func privateProfileFallback(err error) bool {
	if f, ok := err.(*fallbackFailure); ok {
		if !f.emptyGlobal() {
			return false
		}
		if f.schema != nil && !emptyForbidden(f.schema, "/ISteamUserStats/GetSchemaForGame/v2/", `{"game":{}}`) {
			return false
		}
		err = f.player
	}
	return playerErrorIs(err, http.StatusForbidden, "Profile is not public")
}

func (s *SteamClient) fallbackAchievementStats(ctx context.Context, c Config, id string, old Game) (Game, error) {
	var global globalResponse
	var schema schemaResponse
	var player playerResponse
	se := s.get(ctx, "/ISteamUserStats/GetSchemaForGame/v2/", url.Values{"key": {c.APIKey}, "appid": {id}, "l": {"english"}}, &schema)
	if se == nil && schema.Game != nil && !placeholderName(schema.Game.Name, id) && !old.NameOverride && placeholderName(old.Name, id) {
		old.Name = schema.Game.Name
	}
	if se == nil && schema.Game != nil && len(schema.Game.Stats.Achievements) == 0 && old.canConfirmEmpty() && (schema.Game.Stats.Achievements != nil || !old.Tracked && !old.HasStats) {
		old.Known = true
		old.GameTotal = 0
		old.MyTotal = 0
		old.LastAchievement = ""
		old.Error = ""
		old.Warning = ""
		old.LastChecked = timestamp(time.Now())
		old.LegacySteamComplete = nil
		old.SetsStale = len(old.Sets) > 0
		old.normalize()
		return old, nil
	}
	ge := s.get(ctx, "/ISteamUserStats/GetGlobalAchievementPercentagesForApp/v2/", url.Values{"gameid": {id}}, &global)
	all := map[string]bool{}
	if ge == nil && global.Percentages != nil {
		for _, a := range global.Percentages.Achievements {
			if a.Name != "" {
				all[a.Name] = true
			}
		}
	} else if ge == nil {
		ge = errNoGlobal
	}
	if se == nil && schema.Game != nil {
		for _, a := range schema.Game.Stats.Achievements {
			if a.Name != "" {
				all[a.Name] = true
			}
		}
	} else if se == nil {
		se = errNoSchema
	}
	if len(all) == 0 && se == nil && old.canConfirmEmpty() && ge == nil {
		old.Known = true
		old.GameTotal = 0
		old.MyTotal = 0
		old.LastAchievement = ""
		old.Error = ""
		old.Warning = ""
		old.LastChecked = timestamp(time.Now())
		old.LegacySteamComplete = nil
		old.SetsStale = len(old.Sets) > 0
		old.normalize()
		return old, nil
	}
	pe := s.get(ctx, "/ISteamUserStats/GetPlayerAchievements/v1/", url.Values{"key": {c.APIKey}, "steamid": {c.SteamID}, "appid": {id}, "l": {"english"}}, &player)
	if pe != nil || !player.Stats.Success {
		if pe == nil {
			pe = errors.New("GetPlayerAchievements: " + safeDetail(player.Stats.Error, c.APIKey) + " (Personal data unavailable)")
		}
		if len(all) > 0 && (!old.HasTotal() || len(all) > old.GameTotal) {
			old.GameTotal = len(all)
			old.TotalKnown = true
		}
		if len(all) == 0 && (!absentDefinitions(se) || !absentDefinitions(ge)) {
			return old, &fallbackFailure{player: pe, schema: se, global: ge}
		}
		return old, pe
	}
	if player.Stats.Achievements == nil && len(all) > 0 {
		if !old.HasTotal() {
			old.GameTotal = len(all)
			old.TotalKnown = true
		}
		return old, errors.New("GetPlayerAchievements: Missing achievement list")
	}
	if player.Stats.Name != "" && !old.NameOverride && placeholderName(old.Name, id) {
		old.Name = player.Stats.Name
	}
	got := map[string]bool{}
	var latest, earliest int64
	for _, a := range player.Stats.Achievements {
		if a.Name == "" {
			continue
		}
		all[a.Name] = true
		if a.Achieved == 1 {
			if a.Unlock > 0 && (earliest == 0 || a.Unlock < earliest) {
				earliest = a.Unlock
			}
			got[a.Name] = true
			if a.Unlock > latest {
				latest = a.Unlock
			}
		}
	}
	if ge != nil && se != nil {
		return old, errors.Join(se, ge)
	}
	if (ge != nil || se != nil) && old.Known && len(all) < old.GameTotal {
		return old, errors.New("Partial response would reduce total")
	}
	old.MyTotal = len(got)
	old.GameTotal = len(all)
	old.Known = true
	old.LegacySteamComplete = nil
	old.SetsStale = len(old.Sets) > 0
	old.Error = ""
	old.Warning = ""
	old.LastChecked = timestamp(time.Now())
	if ge != nil || se != nil {
		old.Warning = "One achievement definition endpoint was unavailable"
	}
	old.LastAchievement = ""
	if latest > 0 {
		old.LastAchievement = timestamp(time.Unix(latest, 0))
	}
	if earliest > 0 {
		old.FirstAchievement = earlierDate(old.FirstAchievement, timestamp(time.Unix(earliest, 0)))
	}
	if old.Complete() {
		old.Tracked = true
		old.EverCompleted = true
		if old.LastAchievement != "" {
			old.LastCompleted = old.LastAchievement
		}
	}
	old.normalize()
	return old, nil
}
