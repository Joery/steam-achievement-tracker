package main

import (
	"fmt"
)

const databaseSchema = 2

type AchievementSet struct {
	ID                  string `json:"id"`
	Name                string `json:"name"`
	Base                bool   `json:"base"`
	Unlocked            int    `json:"unlocked"`
	Total               int    `json:"total"`
	LastAchievement     string `json:"last_achievement,omitempty"`
	LastCompleted       string `json:"last_completed,omitempty"`
	OfficialComplete    *bool  `json:"steam_complete,omitempty"`
	OfficialCompletedAt string `json:"steam_completed_at,omitempty"`
}

type Game struct {
	Availability        string           `json:"availability,omitempty"`
	StoreMissing        bool             `json:"store_missing,omitempty"`
	Hidden              bool             `json:"hidden,omitempty"`
	IconAttempt         string           `json:"icon_attempt,omitempty"`
	Name                string           `json:"name"`
	NameOverride        bool             `json:"name_override,omitempty"`
	Discovery           string           `json:"discovery,omitempty"`
	MyTotal             int              `json:"my_total"`
	GameTotal           int              `json:"game_total"`
	Known               bool             `json:"counts_known"`
	UnlockedKnown       bool             `json:"unlocked_known,omitempty"`
	TotalKnown          bool             `json:"total_known,omitempty"`
	Tracked             bool             `json:"tracked"`
	HasStats            bool             `json:"has_community_visible_stats,omitempty"`
	Playtime            int              `json:"playtime_forever,omitempty"`
	EverCompleted       bool             `json:"ever_completed"`
	LastAchievement     string           `json:"last_achievement,omitempty"`
	LastCompleted       string           `json:"last_completed,omitempty"`
	IconHash            string           `json:"icon_hash,omitempty"`
	LastChecked         string           `json:"last_checked,omitempty"`
	Error               string           `json:"sync_error,omitempty"`
	Warning             string           `json:"sync_warning,omitempty"`
	LegacySteamComplete *bool            `json:"steam_complete,omitempty"`
	Sets                []AchievementSet `json:"sets,omitempty"`
	SetsStale           bool             `json:"sets_stale,omitempty"`
	IconError           string           `json:"icon_error,omitempty"`
	FirstAchievement    string           `json:"first_achievement,omitempty"`
}

type Database struct {
	LastCounts     *SyncCounts     `json:"last_sync_counts,omitempty"`
	LastSummary    string          `json:"last_summary,omitempty"`
	Version        int             `json:"schema_version"`
	Games          map[string]Game `json:"games"`
	LastSync       string          `json:"last_sync,omitempty"`
	AccountCreated string          `json:"account_created,omitempty"`
	AvatarHash     string          `json:"avatar_hash,omitempty"`
}

func (g Game) OfficialStatus() (*bool, string) {
	if g.SetsStale {
		return nil, ""
	}
	if len(g.Sets) == 0 {
		return g.LegacySteamComplete, ""
	}
	return steamCompletion(g.Sets)
}

func (g Game) HasUnlocked() bool { return g.Known || g.UnlockedKnown }

func (g Game) HasTotal() bool { return g.Known || g.TotalKnown }

func (g Game) Complete() bool { return g.Known && g.GameTotal > 0 && g.MyTotal == g.GameTotal }

func (g Game) Status() string {
	if !g.Known {
		return "Unknown"
	}
	if g.Complete() {
		return "Completed"
	}
	if g.EverCompleted {
		return "Recomplete"
	}
	return "In progress"
}

func (g Game) Percent() int {
	if !g.Known || g.GameTotal <= 0 {
		return 0
	}
	return min(100, 100*g.MyTotal/g.GameTotal)
}

func steamCompletion(sets []AchievementSet) (*bool, string) {
	if len(sets) == 0 {
		return nil, ""
	}
	completed, known := 0, 0
	for _, set := range sets {
		if set.OfficialComplete != nil {
			known++
			if *set.OfficialComplete {
				completed++
			}
		}
	}
	noun := "sets"
	if len(sets) == 1 {
		noun = "set"
	}
	count := fmt.Sprintf("%d/%d %s", completed, len(sets), noun)
	if known < len(sets) {
		if completed > 0 {
			count = fmt.Sprintf("%d+/%d %s", completed, len(sets), noun)
		} else {
			count = fmt.Sprintf("—/%d %s", len(sets), noun)
		}
	}
	if completed > 0 {
		value := true
		return &value, count
	}
	if known == len(sets) {
		value := false
		return &value, count
	}
	return nil, count
}
