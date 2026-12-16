package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"
)

type modernDefinition struct {
	Name  string  `json:"internal_name"`
	Key   *uint32 `json:"internal_key"`
	Group uint32  `json:"groupid"`
}

type modernGroup struct {
	ID    uint32 `json:"groupid"`
	Name  string `json:"localized_name"`
	DLC   uint32 `json:"dlcappid"`
	Total *int   `json:"total_achievements"`
}

type modernSchema struct {
	Achievements []modernDefinition `json:"achievements"`
	Groups       []modernGroup      `json:"groups"`
	Hash         *uint32            `json:"schema_hash"`
	Version      *int               `json:"schema_version"`
}

type modernPlayer struct {
	Achievements []struct {
		Key      *uint32 `json:"internal_key"`
		Unlocked bool    `json:"unlocked"`
		Time     int64   `json:"unlock_time"`
	} `json:"achievements"`
	Groups []struct {
		ID       uint32 `json:"groupid"`
		Eligible *bool  `json:"is_achievable"`
		Complete *bool  `json:"is_completed"`
		Time     int64  `json:"time_completed"`
	} `json:"groups"`
	Hash    *uint32 `json:"schema_hash"`
	Version *int    `json:"schema_version"`
}

func (s *SteamClient) service(ctx context.Context, c Config, method string, args map[string]any, dst any) error {
	return s.serviceRequest(ctx, c, http.MethodGet, method, args, dst)
}

func (s *SteamClient) serviceRequest(ctx context.Context, c Config, verb, method string, args map[string]any, dst any) error {
	payload, e := json.Marshal(args)
	if e != nil {
		return e
	}
	var raw struct {
		Response json.RawMessage `json:"response"`
	}
	if e = s.request(ctx, verb, "/IPlayerService/"+method+"/v1/", url.Values{"key": {c.APIKey}, "input_json": {string(payload)}}, &raw); e != nil {
		return e
	}
	if len(raw.Response) == 0 || string(raw.Response) == "null" || string(raw.Response) == "{}" {
		return fmt.Errorf("%s: Response unavailable", method)
	}
	if e = json.Unmarshal(raw.Response, dst); e != nil {
		return fmt.Errorf("%s: Unsupported response format", method)
	}
	return nil
}

func (s *SteamClient) modernStats(ctx context.Context, c Config, id string, old Game) (Game, error) {
	return s.modernStatsWithProgress(ctx, c, id, old, nil)
}

func (s *SteamClient) modernStatsWithProgress(ctx context.Context, c Config, id string, old Game, progress *AchievementProgress) (Game, error) {
	n, e := strconv.ParseUint(id, 10, 32)
	if e != nil {
		return old, e
	}
	var schema modernSchema
	if e = s.service(ctx, c, "GetGameAchievements", map[string]any{"appid": n, "language": "english"}, &schema); e != nil {
		return old, e
	}
	if len(schema.Achievements) == 0 {
		if schema.Hash != nil && len(schema.Groups) == 0 && progress != nil && progress.Total == 0 && progress.Unlocked == 0 && !old.Tracked && !old.HasStats && old.GameTotal == 0 && old.MyTotal == 0 {
			old.Known, old.UnlockedKnown, old.TotalKnown = true, true, true
			old.LastChecked = timestamp(time.Now())
			old.Error, old.Warning = "", ""
			return old, nil
		}
		return old, errors.New("GetGameAchievements: No positive achievement definitions")
	}
	defs := map[uint32]modernDefinition{}
	names := map[string]bool{}
	for _, d := range schema.Achievements {
		name := strings.ToUpper(d.Name)
		if d.Key == nil || name == "" || names[name] {
			return old, errors.New("GetGameAchievements: Missing or duplicate achievement identity")
		}
		if _, ok := defs[*d.Key]; ok {
			return old, errors.New("GetGameAchievements: Duplicate internal key")
		}
		defs[*d.Key] = d
		names[name] = true
	}
	if !old.HasTotal() || len(defs) > old.GameTotal {
		old.GameTotal = len(defs)
		old.TotalKnown = true
	}
	var player modernPlayer
	if e = s.service(ctx, c, "GetUserAchievements", map[string]any{"appid": n, "steamid": c.SteamID}, &player); e != nil {
		return old, e
	}
	if schema.Hash == nil || player.Hash == nil || *schema.Hash != *player.Hash {
		return old, errors.New("GetUserAchievements: Missing or mismatched schema hash")
	}
	if schema.Version != nil && player.Version != nil && *schema.Version != *player.Version {
		return old, errors.New("GetUserAchievements: Schema version mismatch")
	}
	if len(player.Achievements) == 0 {
		if progress != nil && progress.Unlocked > 0 {
			return old, errors.New("GetUserAchievements: Empty states contradict batch progress")
		}
		if old.HasUnlocked() && old.MyTotal > 0 {
			return old, errors.New("GetUserAchievements: Empty states would erase previously recorded unlocks")
		}
		for _, group := range player.Groups {
			if (group.Complete != nil && *group.Complete) || group.Time > 0 {
				return old, errors.New("GetUserAchievements: Empty states contradict completed groups")
			}
		}
	}
	groupCount := map[uint32]int{}
	groupGot := map[uint32]int{}
	groupTime := map[uint32]int64{}
	seen := map[uint32]bool{}
	got := 0
	var latest int64
	for _, d := range defs {
		groupCount[d.Group]++
	}
	for _, p := range player.Achievements {
		if p.Key == nil || seen[*p.Key] {
			return old, errors.New("GetUserAchievements: Invalid achievement identity")
		}
		seen[*p.Key] = true
		d, ok := defs[*p.Key]
		if !ok {
			return old, errors.New("GetUserAchievements: Unmatched achievement identity")
		}
		if p.Unlocked {
			got++
			groupGot[d.Group]++
			if p.Time > groupTime[d.Group] {
				groupTime[d.Group] = p.Time
			}
			if p.Time > latest {
				latest = p.Time
			}
		}
	}
	if got == 0 && progress != nil && progress.Unlocked > 0 {
		return old, errors.New("GetUserAchievements: Zero unlocks contradict batch progress")
	}
	if got == len(defs) || len(defs) < old.GameTotal {
		var global globalResponse
		if e = s.get(ctx, "/ISteamUserStats/GetGlobalAchievementPercentagesForApp/v2/", url.Values{"gameid": {id}}, &global); e != nil || global.Percentages == nil {
			return old, errors.New("Modern totals could not be verified against global achievements")
		}
		for _, a := range global.Percentages.Achievements {
			if !names[strings.ToUpper(a.Name)] {
				return old, errors.New("Modern schema omits a global achievement")
			}
		}
	}
	g := old
	if g.Name == "" || g.Name == "App "+id {
		var name schemaResponse
		if s.get(ctx, "/ISteamUserStats/GetSchemaForGame/v2/", url.Values{"key": {c.APIKey}, "appid": {id}, "l": {"english"}}, &name) == nil && name.Game != nil && name.Game.Name != "" {
			g.Name = name.Game.Name
		}
	}
	g.Known = true
	g.MyTotal = got
	g.GameTotal = len(defs)
	g.LastChecked = timestamp(time.Now())
	g.Error = ""
	g.Warning = ""
	g.LastAchievement = ""
	if latest > 0 {
		g.LastAchievement = timestamp(time.Unix(latest, 0))
	}
	if g.Complete() {
		g.Tracked = true
		g.EverCompleted = true
		if g.LastAchievement != "" {
			g.LastCompleted = g.LastAchievement
		}
	}
	g.SteamComplete = nil
	g.Sets = nil
	g.SetsStale = false
	groups := map[uint32]modernGroup{}
	var baseCandidates []uint32
	for _, sg := range schema.Groups {
		if _, exists := groups[sg.ID]; exists {
			return g, nil
		}
		groups[sg.ID] = sg
		if sg.DLC == 0 && groupCount[sg.ID] > 0 {
			baseCandidates = append(baseCandidates, sg.ID)
		}
	}
	base := uint32(0)
	baseOK := false
	if sg, ok := groups[0]; ok && sg.DLC == 0 && groupCount[0] > 0 {
		baseOK = true
	} else if len(baseCandidates) == 1 {
		base = baseCandidates[0]
		baseOK = true
	}
	if len(groups) == 0 || !baseOK {
		return g, nil
	}
	for id, n := range groupCount {
		sg, ok := groups[id]
		if !ok || (sg.Total != nil && *sg.Total != n) {
			return g, nil
		}
	}
	previous := map[string]AchievementSet{}
	for _, sg := range old.Sets {
		previous[sg.ID] = sg
	}
	officialKnown := true
	officialComplete := true
	eligible := 0
	for id, n := range groupCount {
		sg := groups[id]
		set := AchievementSet{ID: strconv.FormatUint(uint64(id), 10), Name: sg.Name, Base: id == base, Unlocked: groupGot[id], Total: n}
		if set.Name == "" {
			if set.Base {
				set.Name = "Base game"
			} else {
				set.Name = "Set " + set.ID
			}
		}
		if groupTime[id] > 0 {
			set.LastAchievement = timestamp(time.Unix(groupTime[id], 0))
		}
		if set.Unlocked == set.Total {
			set.LastCompleted = set.LastAchievement
		}
		if set.LastCompleted == "" {
			set.LastCompleted = previous[set.ID].LastCompleted
		}
		found := false
		for _, p := range player.Groups {
			if p.ID != id {
				continue
			}
			if found {
				officialKnown = false
			}
			found = true
			set.OfficialComplete = p.Complete
			set.Eligible = p.Eligible
			if p.Time > 0 {
				set.OfficialCompletedAt = timestamp(time.Unix(p.Time, 0))
			}
			if p.Eligible == nil {
				officialKnown = false
			} else if *p.Eligible {
				eligible++
				if p.Complete == nil {
					officialKnown = false
				} else if !*p.Complete {
					officialComplete = false
				}
			}
		}
		if !found {
			officialKnown = false
		}
		g.Sets = append(g.Sets, set)
	}
	sort.Slice(g.Sets, func(i, j int) bool {
		if g.Sets[i].Base != g.Sets[j].Base {
			return g.Sets[i].Base
		}
		return g.Sets[i].ID < g.Sets[j].ID
	})
	if officialKnown && eligible > 0 {
		g.SteamComplete = &officialComplete
	}
	return g, nil
}

func (s *SteamClient) preferredStats(ctx context.Context, c Config, id string, old Game, modern bool) (Game, error) {
	return s.preferredStatsWithProgress(ctx, c, id, old, modern, nil)
}

func (s *SteamClient) preferredStatsWithProgress(ctx context.Context, c Config, id string, old Game, modern bool, progress *AchievementProgress) (Game, error) {
	if !modern {
		return s.stats(ctx, c, id, old)
	}
	g, modernErr := s.modernStatsWithProgress(ctx, c, id, old, progress)
	if modernErr != nil {
		detail := strings.ToLower(modernErr.Error())
		if strings.Contains(detail, "schema") && strings.Contains(detail, "mismatch") && ctx.Err() == nil {
			g, modernErr = s.modernStatsWithProgress(ctx, c, id, old, progress)
		}
	}
	if modernErr == nil {
		return g, nil
	}
	if g.HasTotal() && (!old.HasTotal() || g.GameTotal > old.GameTotal) {
		old.GameTotal = g.GameTotal
		old.TotalKnown = true
	}
	legacy, legacyErr := s.stats(ctx, c, id, old)
	if legacyErr == nil {
		if legacy.MyTotal == 0 && ((progress != nil && progress.Unlocked > 0) || (old.HasUnlocked() && old.MyTotal > 0)) {
			return old, fmt.Errorf("Modern: %w; Legacy: Zero would contradict known unlocks", modernErr)
		}
		return legacy, nil
	}
	return legacy, fmt.Errorf("Modern: %w; Legacy: %w", modernErr, legacyErr)
}
