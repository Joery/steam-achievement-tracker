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
	if err := s.get(ctx, "/IPlayerService/GetRecentlyPlayedGames/v1/", url.Values {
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
	err := s.get(ctx, "/ISteamUserStats/GetSchemaForGame/v2/", url.Values {
		"key": {c.APIKey}, "appid": {id}, "l": {"english"},
	}, &reply)
	if err == nil && reply.Game != nil && !placeholderName(reply.Game.Name, id) {
		return reply.Game.Name, nil
	}
	if s.storeBase != "" && validAppID(id) && ctx.Err() == nil {
		if err := s.pace(ctx); err != nil {
			return "", err
		}
		query := url.Values{"appids": {id}, "l": {"english"}}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, s.storeBase+"/api/appdetails?"+query.Encode(), nil)
		if err == nil {
			response, err := s.client.Do(req)
			if err == nil {
				defer response.Body.Close()
				var details map[string]struct {
					Success bool `json:"success"`
					Data    struct {
						Name string `json:"name"`
					} `json:"data"`
				}
				if response.StatusCode == http.StatusOK && json.NewDecoder(io.LimitReader(response.Body, 4<<20)).Decode(&details) == nil {
					if item, ok := details[id]; ok && item.Success && !placeholderName(item.Data.Name, id) {
						return item.Data.Name, nil
					}
				}
			}
		}
	}
	return "", fmt.Errorf("Game name unavailable")
}
