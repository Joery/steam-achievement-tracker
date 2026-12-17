package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"image"
	"image/jpeg"
	_ "image/png"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

type SteamClient struct {
	base      string
	storeBase string
	client    *http.Client
	mu        sync.Mutex
	next      time.Time
	interval  time.Duration
}

func newSteamClient() *SteamClient {
	return &SteamClient{base: "https://api.steampowered.com", storeBase: "https://store.steampowered.com", client: &http.Client{Timeout: 25 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}, interval: 200 * time.Millisecond}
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

type steamError struct {
	Code   int
	Path   string
	Detail string
}

func (e *steamError) Error() string {
	return fmt.Sprintf("%s: Steam HTTP %d%s", e.Path, e.Code, func() string {
		if e.Detail != "" {
			return " — " + e.Detail
		}
		return ""
	}())
}

func forbidden(e error) bool {
	if e == nil {
		return false
	}
	if se, ok := e.(*steamError); ok {
		return se.Code == 403 || se.Code == 401
	}
	if joined, ok := e.(interface{ Unwrap() []error }); ok {
		for _, child := range joined.Unwrap() {
			if forbidden(child) {
				return true
			}
		}
		return false
	}
	return forbidden(errors.Unwrap(e))
}

var htmlTags = regexp.MustCompile(`<[^>]*>`)
var secretPattern = regexp.MustCompile(`(?i)[a-f0-9]{32,}|(?:https?://[^\s]+)|(?:[0-9]{17})`)

func safeDetail(raw, key string) string {
	if key != "" {
		raw = strings.ReplaceAll(raw, key, "[redacted]")
	}
	raw = html.UnescapeString(htmlTags.ReplaceAllString(raw, " "))
	raw = secretPattern.ReplaceAllString(raw, "[redacted]")
	raw = strings.Join(strings.Fields(raw), " ")
	r := []rune(raw)
	if len(r) > 220 {
		raw = string(r[:220]) + "…"
	}
	return raw
}

func (s *SteamClient) get(ctx context.Context, path string, q url.Values, dst any) error {
	return s.request(ctx, http.MethodGet, path, q, dst)
}

func (s *SteamClient) request(ctx context.Context, method, path string, q url.Values, dst any) error {
	var last error
	q.Set("format", "json")
	q.Set("cachebuster", strconv.FormatInt(time.Now().UnixNano(), 10))
	for i := 0; i < 3; i++ {
		if e := s.pace(ctx); e != nil {
			return e
		}
		endpoint := s.base + path
		var body io.Reader
		if method == http.MethodPost {
			body = strings.NewReader(q.Encode())
		} else {
			endpoint += "?" + q.Encode()
		}
		req, e := http.NewRequestWithContext(ctx, method, endpoint, body)
		if e != nil {
			return errors.New("Could not create Steam request")
		}
		if method == http.MethodPost {
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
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
			raw, _ := io.ReadAll(io.LimitReader(resp.Body, 8192))
			resp.Body.Close()
			last = &steamError{Code: code, Path: path, Detail: safeDetail(string(raw), q.Get("key"))}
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
		return reply.Response.Games, nil
	}
	games, err := fetch()
	if err == nil || ctx.Err() != nil {
		return games, err
	}
	var status *steamError
	if errors.As(err, &status) && (status.Code == 429 || status.Code == 408 || status.Code >= 500) {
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

func (s *SteamClient) stats(ctx context.Context, c Config, id string, old Game) (Game, error) {
	var global globalResponse
	var schema schemaResponse
	var player playerResponse
	se := s.get(ctx, "/ISteamUserStats/GetSchemaForGame/v2/", url.Values{"key": {c.APIKey}, "appid": {id}, "l": {"english"}}, &schema)
	if se == nil && schema.Game != nil && len(schema.Game.Stats.Achievements) == 0 && old.GameTotal == 0 && !old.Tracked && !old.HasStats {
		old.Known = true
		old.GameTotal = 0
		old.MyTotal = 0
		old.LastAchievement = ""
		old.Error = ""
		old.Warning = ""
		old.LastChecked = timestamp(time.Now())
		old.SteamComplete = nil
		old.SetsStale = len(old.Sets) > 0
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
		ge = errors.New("Global achievement list missing")
	}
	if se == nil && schema.Game != nil {
		if schema.Game.Name != "" && !old.NameOverride && placeholderName(old.Name, id) {
			old.Name = schema.Game.Name
		}
		for _, a := range schema.Game.Stats.Achievements {
			if a.Name != "" {
				all[a.Name] = true
			}
		}
	} else if se == nil {
		se = errors.New("Game schema missing")
	}
	if len(all) == 0 && se == nil && old.GameTotal == 0 && !old.Tracked {
		old.Known = true
		old.GameTotal = 0
		old.MyTotal = 0
		old.LastAchievement = ""
		old.Error = ""
		old.Warning = ""
		old.LastChecked = timestamp(time.Now())
		old.SteamComplete = nil
		old.SetsStale = len(old.Sets) > 0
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
	var latest int64
	for _, a := range player.Stats.Achievements {
		if a.Name == "" {
			continue
		}
		all[a.Name] = true
		if a.Achieved == 1 {
			got[a.Name] = true
			if a.Unlock > latest {
				latest = a.Unlock
			}
		}
	}
	if ge != nil && se != nil {
		return old, errors.New("Both achievement definition requests failed")
	}
	if (ge != nil || se != nil) && old.Known && len(all) < old.GameTotal {
		return old, errors.New("Partial response would reduce total")
	}
	old.MyTotal = len(got)
	old.GameTotal = len(all)
	old.Known = true
	old.SteamComplete = nil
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
	if old.Complete() {
		old.Tracked = true
		old.EverCompleted = true
		if old.LastAchievement != "" {
			old.LastCompleted = old.LastAchievement
		}
	}
	return old, nil
}

func (s *SteamClient) icon(ctx context.Context, dir, id, hash string) bool {
	if !validAppID(id) {
		return false
	}
	p := filepath.Join(dir, "icons", id+".jpg")
	if f, e := os.Open(p); e == nil {
		_, _, err := image.DecodeConfig(f)
		f.Close()
		if err == nil {
			return true
		}
	}
	urls := []string{}
	if validHex(hash, 40) {
		urls = append(urls, "https://cdn.cloudflare.steamstatic.com/steamcommunity/public/images/apps/"+id+"/"+hash+".jpg", "https://cdn.akamai.steamstatic.com/steamcommunity/public/images/apps/"+id+"/"+hash+".jpg", "https://media.steampowered.com/steamcommunity/public/images/apps/"+id+"/"+hash+".jpg")
	}
	urls = append(urls,
		"https://shared.fastly.steamstatic.com/store_item_assets/steam/apps/"+id+"/capsule_184x69.jpg",
		"https://shared.fastly.steamstatic.com/store_item_assets/steam/apps/"+id+"/library_600x900.jpg",
		"https://cdn.cloudflare.steamstatic.com/steam/apps/"+id+"/header.jpg",
		"https://cdn.akamai.steamstatic.com/steam/apps/"+id+"/capsule_184x69.jpg")
	for _, u := range urls {
		if ctx.Err() != nil {
			return false
		}
		req, e := http.NewRequestWithContext(ctx, "GET", u, nil)
		if e != nil {
			continue
		}
		r, e := s.client.Do(req)
		if e != nil {
			continue
		}
		b, e := io.ReadAll(io.LimitReader(r.Body, 2<<20))
		r.Body.Close()
		if e != nil || r.StatusCode != 200 {
			continue
		}
		cfg, _, e := image.DecodeConfig(bytes.NewReader(b))
		if e != nil || cfg.Width < 8 || cfg.Height < 8 || cfg.Width > 2048 || cfg.Height > 2048 {
			continue
		}
		im, _, e := image.Decode(bytes.NewReader(b))
		if e != nil {
			continue
		}
		var out bytes.Buffer
		if jpeg.Encode(&out, im, &jpeg.Options{Quality: 85}) == nil && atomicWrite(p, out.Bytes()) == nil {
			return true
		}
	}
	return false
}
