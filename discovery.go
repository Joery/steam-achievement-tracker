package main

import (
	"context"
	"strconv"
)

type AchievementProgress struct {
	Unlocked int
	Total    int
}

func (s *SteamClient) achievementProgress(ctx context.Context, c Config, ids []string) (map[string]AchievementProgress, error) {
	out := make(map[string]AchievementProgress)
	const batchSize = 100
	for start := 0; start < len(ids); start += batchSize {
		end := min(start+batchSize, len(ids))
		appids := make([]uint32, 0, end-start)
		requested := make(map[string]bool)
		for _, id := range ids[start:end] {
			if !validAppID(id) {
				continue
			}
			n, _ := strconv.ParseUint(id, 10, 32)
			appids = append(appids, uint32(n))
			requested[id] = true
		}
		if len(appids) == 0 {
			continue
		}
		var reply struct {
			Progress []struct {
				AppID    uint32 `json:"appid"`
				Unlocked *int   `json:"unlocked"`
				Total    *int   `json:"total"`
			} `json:"achievement_progress"`
		}
		if err := s.service(ctx, c, "GetAchievementsProgress", map[string]any{
			"steamid": c.SteamID, "appids": appids, "language": "english", "include_unvetted_apps": true,
		}, &reply); err != nil {
			return out, err
		}
		seen := make(map[string]bool)
		for _, p := range reply.Progress {
			id := strconv.FormatUint(uint64(p.AppID), 10)
			if !requested[id] {
				continue
			}
			if seen[id] {
				delete(out, id)
				continue
			}
			seen[id] = true
			if p.Total == nil || *p.Total < 0 {
				continue
			}
			unlocked := 0
			if p.Unlocked != nil {
				unlocked = *p.Unlocked
			}
			if unlocked < 0 || unlocked > *p.Total {
				continue
			}
			out[id] = AchievementProgress{Unlocked: unlocked, Total: *p.Total}
		}
	}
	return out, nil
}
