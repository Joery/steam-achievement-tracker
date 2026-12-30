package main

import (
	"context"
	"errors"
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
		Complete *bool  `json:"is_completed"`
		Time     int64  `json:"time_completed"`
	} `json:"groups"`
	Hash    *uint32 `json:"schema_hash"`
	Version *int    `json:"schema_version"`
}

var errNoDefinitions = errors.New("GetGameAchievements: No positive achievement definitions")

func (s *SteamClient) modernAchievementStats(ctx context.Context, c Config, id string, old Game, progress *AchievementProgress) (Game, int, error) {
	schemaTotal := 0
	n, e := strconv.ParseUint(id, 10, 32)
	if e != nil {
		return old, schemaTotal, e
	}
	var schema modernSchema
	if e = s.service(ctx, c, "GetGameAchievements", map[string]any{"appid": n, "language": "english"}, &schema); e != nil {
		return old, schemaTotal, e
	}
	if len(schema.Achievements) == 0 {
		if schema.Hash != nil && len(schema.Groups) == 0 && progress != nil && progress.Total == 0 && progress.Unlocked == 0 && old.canConfirmEmpty() {
			old.Known, old.UnlockedKnown, old.TotalKnown = true, false, false
			old.LastChecked = timestamp(time.Now())
			old.Error, old.Warning = "", ""
			return old, schemaTotal, nil
		}
		return old, schemaTotal, errNoDefinitions
	}
	defs := map[uint32]modernDefinition{}
	names := map[string]bool{}
	for _, d := range schema.Achievements {
		name := strings.ToUpper(d.Name)
		if d.Key == nil || name == "" || names[name] {
			return old, schemaTotal, errors.New("GetGameAchievements: Missing or duplicate achievement identity")
		}
		if _, ok := defs[*d.Key]; ok {
			return old, schemaTotal, errors.New("GetGameAchievements: Duplicate internal key")
		}
		defs[*d.Key] = d
		names[name] = true
	}
	schemaTotal = len(defs)
	if !old.HasTotal() || len(defs) > old.GameTotal {
		old.GameTotal = len(defs)
		old.TotalKnown = true
	}
	var player modernPlayer
	if e = s.service(ctx, c, "GetUserAchievements", map[string]any{"appid": n, "steamid": c.SteamID}, &player); e != nil {
		return old, schemaTotal, e
	}
	if schema.Hash == nil || player.Hash == nil || *schema.Hash != *player.Hash {
		return old, schemaTotal, errors.New("GetUserAchievements: Missing or mismatched schema hash")
	}
	if schema.Version != nil && player.Version != nil && *schema.Version != *player.Version {
		return old, schemaTotal, errors.New("GetUserAchievements: Schema version mismatch")
	}
	if len(player.Achievements) == 0 {
		if progress != nil && progress.Unlocked > 0 {
			return old, schemaTotal, errors.New("GetUserAchievements: Empty states contradict batch progress")
		}
		for _, group := range player.Groups {
			if (group.Complete != nil && *group.Complete) || group.Time > 0 {
				return old, schemaTotal, errors.New("GetUserAchievements: Empty states contradict completed groups")
			}
		}
	}
	groupCount := map[uint32]int{}
	groupGot := map[uint32]int{}
	groupTime := map[uint32]int64{}
	seen := map[uint32]bool{}
	got := 0
	var latest, earliest int64
	for _, d := range defs {
		groupCount[d.Group]++
	}
	for _, p := range player.Achievements {
		if p.Key == nil || seen[*p.Key] {
			return old, schemaTotal, errors.New("GetUserAchievements: Invalid achievement identity")
		}
		seen[*p.Key] = true
		d, ok := defs[*p.Key]
		if !ok {
			return old, schemaTotal, errors.New("GetUserAchievements: Unmatched achievement identity")
		}
		if p.Unlocked {
			if p.Time > 0 && (earliest == 0 || p.Time < earliest) {
				earliest = p.Time
			}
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
	if got == 0 && old.MyTotal > 0 && (len(player.Achievements) == 0 || progress == nil || progress.Total != len(defs)) {
		return old, schemaTotal, errors.New("GetUserAchievements: Zero would erase previously recorded unlocks")
	}
	if got == 0 && progress != nil && progress.Unlocked > 0 {
		return old, schemaTotal, errors.New("GetUserAchievements: Zero unlocks contradict batch progress")
	}
	if got == len(defs) || len(defs) < old.GameTotal {
		var global globalResponse
		if e = s.get(ctx, "/ISteamUserStats/GetGlobalAchievementPercentagesForApp/v2/", url.Values{"gameid": {id}}, &global); e != nil || global.Percentages == nil {
			return old, schemaTotal, errors.New("Modern totals could not be verified against global achievements")
		}
		for _, a := range global.Percentages.Achievements {
			if !names[strings.ToUpper(a.Name)] {
				return old, schemaTotal, errors.New("Modern schema omits a global achievement")
			}
		}
	}
	g := old
	g.Known = true
	g.UnlockedKnown, g.TotalKnown = false, false
	g.MyTotal = got
	g.GameTotal = len(defs)
	g.LastChecked = timestamp(time.Now())
	g.Error = ""
	g.Warning = ""
	g.LastAchievement = lastUnlockDate(old.LastAchievement, old.MyTotal, got, latest)
	if earliest > 0 {
		g.FirstAchievement = earlierDate(g.FirstAchievement, timestamp(time.Unix(earliest, 0)))
	}
	if g.Complete() {
		g.Tracked = true
		g.EverCompleted = true
		if g.LastAchievement != "" {
			g.LastCompleted = g.LastAchievement
		}
	}
	g.LegacySteamComplete = nil
	g.Sets = nil
	g.SetsStale = false
	groups := map[uint32]modernGroup{}
	var baseCandidates []uint32
	for _, sg := range schema.Groups {
		if _, exists := groups[sg.ID]; exists {
			return g, schemaTotal, nil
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
		return g, schemaTotal, nil
	}
	for id, n := range groupCount {
		sg, ok := groups[id]
		if !ok || (sg.Total != nil && *sg.Total != n) {
			return g, schemaTotal, nil
		}
	}
	previous := map[string]AchievementSet{}
	for _, sg := range old.Sets {
		previous[sg.ID] = sg
	}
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
		prior := previous[set.ID]
		set.LastAchievement = lastUnlockDate(prior.LastAchievement, prior.Unlocked, set.Unlocked, groupTime[id])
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
				set.OfficialComplete = nil
				set.OfficialCompletedAt = ""
				break
			}
			found = true
			set.OfficialComplete = p.Complete
			if p.Time > 0 {
				set.OfficialCompletedAt = timestamp(time.Unix(p.Time, 0))
			}
		}
		g.Sets = append(g.Sets, set)
	}
	sort.Slice(g.Sets, func(i, j int) bool {
		if g.Sets[i].Base != g.Sets[j].Base {
			return g.Sets[i].Base
		}
		return g.Sets[i].ID < g.Sets[j].ID
	})
	return g, schemaTotal, nil
}
