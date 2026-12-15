package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
)

type SteamClient struct {
	base     string
	client   *http.Client
	mu       sync.Mutex
	next     time.Time
	interval time.Duration
}

func newSteamClient() *SteamClient {
	return &SteamClient{base: "https://api.steampowered.com", client: &http.Client{Timeout: 25 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}, interval: 200 * time.Millisecond}
}

func (s *SteamClient) pace(ctx context.Context) error {
	s.mu.Lock()
	now := time.Now()
	when := s.next
	if when.Before(now) {
		when = now
	}
	s.next = when.Add(s.interval)
	s.mu.Unlock()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(time.Until(when)):
		return nil
	}
}

func (s *SteamClient) deferRequests(wait time.Duration) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if t := time.Now().Add(wait); t.After(s.next) {
		s.next = t
	}
}

func (s *SteamClient) get(ctx context.Context, path string, q url.Values, dst any) error {
	var last error
	q.Set("format", "json")
	q.Set("cachebuster", strconv.FormatInt(time.Now().UnixNano(), 10))
	for i := 0; i < 3; i++ {
		if e := s.pace(ctx); e != nil {
			return e
		}
		req, e := http.NewRequestWithContext(ctx, "GET", s.base+path+"?"+q.Encode(), nil)
		if e != nil {
			return errors.New("Could not create Steam request")
		}
		req.Header.Set("Accept", "application/json")
		req.Header.Set("User-Agent", "SteamAchievementTracker/"+version)
		req.Header.Set("Cache-Control", "no-cache")
		resp, e := s.client.Do(req)
		if e != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			last = errors.New("Steam request failed or timed out")
		} else {
			if resp.StatusCode == 200 {
				b, e := io.ReadAll(io.LimitReader(resp.Body, 32<<20))
				resp.Body.Close()
				if e != nil {
					return errors.New("Could not read Steam response")
				}
				if e = json.Unmarshal(b, dst); e != nil {
					return errors.New("Steam returned invalid or unexpected JSON")
				}
				return nil
			}
			code := resp.StatusCode
			retryAfter := resp.Header.Get("Retry-After")
			resp.Body.Close()
			last = fmt.Errorf("Steam HTTP %d", code)
			if code != 429 && code != 408 && code < 500 {
				return last
			}
			if code == 429 {
				wait := time.Duration(5*(i+1)) * time.Second
				if n, e := strconv.Atoi(retryAfter); e == nil && n > 0 {
					wait = min(time.Duration(n)*time.Second, 2*time.Minute)
				} else if t, e := http.ParseTime(retryAfter); e == nil && time.Until(t) > 0 {
					wait = min(time.Until(t), 2*time.Minute)
				}
				s.deferRequests(wait)
			}
		}
		if i < 2 {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(time.Duration(i+1) * time.Second):
			}
		}
	}
	return last
}

type OwnedGame struct {
	AppID uint32 `json:"appid"`
	Name  string `json:"name"`
	Icon  string `json:"img_icon_url"`
}

func (s *SteamClient) owned(ctx context.Context, c Config) ([]OwnedGame, error) {
	var r struct {
		Response struct {
			Count *int        `json:"game_count"`
			Games []OwnedGame `json:"games"`
		} `json:"response"`
	}
	e := s.get(ctx, "/IPlayerService/GetOwnedGames/v1/", url.Values{"key": {c.APIKey}, "steamid": {c.SteamID}, "include_appinfo": {"1"}, "include_played_free_games": {"1"}}, &r)
	if e != nil {
		return nil, e
	}
	if r.Response.Count == nil && r.Response.Games == nil {
		return nil, errors.New("Steam library is not visible. Make game details public in your Steam privacy settings.")
	}
	return r.Response.Games, nil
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
	var r struct {
		Response struct {
			Players []struct {
				ID   string `json:"steamid"`
				Name string `json:"personaname"`
			} `json:"players"`
		} `json:"response"`
	}
	if e := s.get(ctx, "/ISteamUser/GetPlayerSummaries/v2/", url.Values{"key": {key}, "steamids": {id}}, &r); e != nil {
		return "", "", e
	}
	for _, p := range r.Response.Players {
		if p.ID == id {
			return id, p.Name, nil
		}
	}
	return "", "", errors.New("Steam account not found")
}
