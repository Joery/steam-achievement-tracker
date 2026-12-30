package main

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strings"
)

type OwnedGame struct {
	AppID    uint32 `json:"appid"`
	Name     string `json:"name"`
	Icon     string `json:"img_icon_url"`
	HasStats bool   `json:"has_community_visible_stats"`
	Playtime int    `json:"playtime_forever"`
}

func (s *SteamClient) owned(ctx context.Context, c Config) ([]OwnedGame, error) {
	query := url.Values{
		"key": {c.APIKey}, "steamid": {c.SteamID}, "include_appinfo": {"1"},
		"include_played_free_games": {"1"}, "skip_unvetted_apps": {"0"},
		"include_free_sub": {"1"}, "include_family_licenses": {"1"}, "include_all_free_games": {"1"},
	}
	fetch := func() ([]OwnedGame, error) {
		var reply struct {
			Response struct {
				Count *int        `json:"game_count"`
				Games []OwnedGame `json:"games"`
			} `json:"response"`
		}
		if err := s.get(ctx, "/IPlayerService/GetOwnedGames/v1/", query, &reply); err != nil {
			return nil, err
		}
		if reply.Response.Count == nil && reply.Response.Games == nil {
			return nil, errors.New("Steam library is not accessible with this API-key.")
		}
		if count := reply.Response.Count; count != nil && *count != len(reply.Response.Games) {
			return nil, errors.New("Steam returned an incomplete library")
		}
		seen := make(map[uint32]bool, len(reply.Response.Games))
		for _, game := range reply.Response.Games {
			if game.AppID == 0 || seen[game.AppID] {
				return nil, errors.New("Steam returned an invalid or duplicate library App ID")
			}
			seen[game.AppID] = true
		}
		return reply.Response.Games, nil
	}
	games, err := fetch()
	if err == nil || ctx.Err() != nil {
		return games, err
	}
	var status *steamError
	if errors.As(err, &status) && (status.Code == http.StatusTooManyRequests || status.Code == http.StatusRequestTimeout || status.Code >= http.StatusInternalServerError) {
		return nil, err
	}
	query.Del("include_free_sub")
	query.Del("include_family_licenses")
	query.Del("include_all_free_games")
	return fetch()
}

func (s *SteamClient) resolve(ctx context.Context, key, input string) (string, string, error) {
	id := strings.TrimSpace(input)
	if !validSteamID(id) {
		raw := id
		if !strings.Contains(raw, "://") {
			raw = "https://" + raw
		}
		u, e := url.Parse(raw)
		if e != nil || u.Hostname() != "steamcommunity.com" {
			return "", "", errors.New("Enter a SteamID64 or a steamcommunity.com/id/... profile URL")
		}
		parts := strings.Split(strings.Trim(u.Path, "/"), "/")
		if len(parts) != 2 {
			return "", "", errors.New("Invalid Steam profile URL")
		}
		if parts[0] == "profiles" && validSteamID(parts[1]) {
			id = parts[1]
		} else if parts[0] == "id" && parts[1] != "" {
			var r struct {
				Response struct {
					ID      string `json:"steamid"`
					Success int    `json:"success"`
				} `json:"response"`
			}
			if e = s.get(ctx, "/ISteamUser/ResolveVanityURL/v1/", url.Values{"key": {key}, "vanityurl": {parts[1]}}, &r); e != nil {
				return "", "", e
			}
			if r.Response.Success != 1 || !validSteamID(r.Response.ID) {
				return "", "", errors.New("Steam profile could not be resolved")
			}
			id = r.Response.ID
		} else {
			return "", "", errors.New("Invalid Steam profile URL")
		}
	}
	player, err := s.profile(ctx, Config{SteamID: id, APIKey: key})
	if err != nil {
		return "", "", err
	}
	return id, player.Name, nil
}

type steamProfile struct {
	ID           string `json:"steamid"`
	Name         string `json:"personaname"`
	Avatar       string `json:"avatar"`
	AvatarMedium string `json:"avatarmedium"`
	AvatarFull   string `json:"avatarfull"`
	AvatarHash   string `json:"avatarhash"`
	Created      int64  `json:"timecreated"`
}

func (s *SteamClient) profile(ctx context.Context, c Config) (steamProfile, error) {
	var result struct {
		Response struct {
			Players []steamProfile `json:"players"`
		} `json:"response"`
	}
	if err := s.get(ctx, "/ISteamUser/GetPlayerSummaries/v2/", url.Values{"key": {c.APIKey}, "steamids": {c.SteamID}}, &result); err != nil {
		return steamProfile{}, err
	}
	for _, p := range result.Response.Players {
		if p.ID == c.SteamID {
			return p, nil
		}
	}
	return steamProfile{}, errors.New("Steam account not found")
}
