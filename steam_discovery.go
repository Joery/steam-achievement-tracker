package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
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

func (s *SteamClient) lastPlayed(ctx context.Context, c Config) ([]OwnedGame, error) {
	var reply struct {
		Games []OwnedGame `json:"games"`
	}
	if err := s.service(ctx, c, "ClientGetLastPlayedTimes", map[string]any{"min_last_played": 0}, &reply); err != nil {
		return nil, err
	}
	return reply.Games, nil
}

func (s *SteamClient) recentlyPlayed(ctx context.Context, c Config) ([]OwnedGame, error) {
	var reply struct {
		Response struct {
			Games []OwnedGame `json:"games"`
		} `json:"response"`
	}
	if err := s.get(ctx, "/IPlayerService/GetRecentlyPlayedGames/v1/", url.Values{
		"key": {c.APIKey}, "steamid": {c.SteamID}, "count": {"0"},
	}, &reply); err != nil {
		return nil, err
	}
	return reply.Response.Games, nil
}

func placeholderName(name, id string) bool {
	return strings.TrimSpace(name) == "" || name == "App "+id
}

func (s *SteamClient) gameName(ctx context.Context, c Config, id string) (string, error) {
	var reply schemaResponse
	err := s.get(ctx, "/ISteamUserStats/GetSchemaForGame/v2/", url.Values{
		"key": {c.APIKey}, "appid": {id}, "l": {"english"},
	}, &reply)
	if err == nil && reply.Game != nil && !placeholderName(reply.Game.Name, id) {
		return reply.Game.Name, nil
	}
	if info, ok := s.storeDetails(ctx, id); ok && !placeholderName(info.Name, id) {
		return info.Name, nil
	}
	return "", fmt.Errorf("Game name unavailable")
}

type storeInfo struct {
	Name    string `json:"name"`
	AppID   uint32 `json:"steam_appid"`
	Release struct {
		Upcoming *bool `json:"coming_soon"`
	} `json:"release_date"`
	Type       string `json:"type"`
	Categories []struct {
		ID int `json:"id"`
	} `json:"categories"`
	Achievements *struct {
		Total *int `json:"total"`
	} `json:"achievements"`
	Missing bool `json:"-"`
}

func (info storeInfo) releasedWithoutAchievements() bool {
	const steamAchievements = 22
	if info.Type != "game" || info.AppID == 0 || info.Release.Upcoming == nil || *info.Release.Upcoming || len(info.Categories) == 0 {
		return false
	}
	if a := info.Achievements; a != nil && (a.Total == nil || *a.Total != 0) {
		return false
	}
	for _, category := range info.Categories {
		if category.ID <= 0 || category.ID == steamAchievements {
			return false
		}
	}
	return true
}

func (s *SteamClient) storeDetails(ctx context.Context, id string) (storeInfo, bool) {
	if s.storeBase == "" || !validAppID(id) || ctx.Err() != nil || s.pace(ctx) != nil {
		return storeInfo{}, false
	}
	query := url.Values{"appids": {id}, "l": {"english"}, "filters": {"basic,release_date,categories,achievements"}}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, s.storeBase+"/api/appdetails?"+query.Encode(), nil)
	if err != nil {
		return storeInfo{}, false
	}
	response, err := s.client.Do(req)
	if err != nil {
		return storeInfo{}, false
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return storeInfo{}, false
	}
	var details map[string]struct {
		Success *bool     `json:"success"`
		Data    storeInfo `json:"data"`
	}
	if json.NewDecoder(io.LimitReader(response.Body, 4<<20)).Decode(&details) != nil {
		return storeInfo{}, false
	}
	item := details[id]
	if item.Success == nil {
		return storeInfo{}, false
	}
	if !*item.Success {
		return storeInfo{Missing: true}, true
	}
	if item.Data.AppID != 0 && strconv.FormatUint(uint64(item.Data.AppID), 10) != id {
		return storeInfo{}, false
	}
	if placeholderName(item.Data.Name, id) {
		return storeInfo{}, false
	}
	return item.Data, true
}
