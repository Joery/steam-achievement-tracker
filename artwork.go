package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/jpeg"
	_ "image/png"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

func validCachedIcon(path string) bool {
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	cfg, _, err := image.DecodeConfig(f)
	return err == nil && cfg.Width == cfg.Height && cfg.Width >= 8 && cfg.Width <= 2048
}

func (s *SteamClient) downloadSquare(ctx context.Context, address, path string) error {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
	if err != nil {
		return errors.New("Invalid icon URL")
	}
	res, err := s.client.Do(req)
	if err != nil {
		return errors.New("Icon download failed")
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return fmt.Errorf("Icon HTTP %d", res.StatusCode)
	}
	const maxSize = 2 << 20
	body, err := io.ReadAll(io.LimitReader(res.Body, maxSize+1))
	if err != nil || len(body) > maxSize {
		return errors.New("Invalid icon size")
	}
	cfg, _, err := image.DecodeConfig(bytes.NewReader(body))
	if err != nil || cfg.Width != cfg.Height || cfg.Width < 8 || cfg.Width > 2048 {
		return errors.New("Icon is not a square image")
	}
	img, _, err := image.Decode(bytes.NewReader(body))
	if err != nil {
		return errors.New("Icon cannot be decoded")
	}
	var result bytes.Buffer
	if err := jpeg.Encode(&result, img, &jpeg.Options{Quality: 90}); err != nil {
		return errors.New("Icon cannot be encoded")
	}
	return atomicWrite(path, result.Bytes())
}

func (s *SteamClient) storeIconHash(ctx context.Context, id string) (string, error) {
	n, err := strconv.ParseUint(id, 10, 32)
	if err != nil || !validAppID(id) {
		return "", errors.New("Invalid App ID")
	}
	payload, err := json.Marshal(map[string]any{
		"ids":          []map[string]uint64{{"appid": n}},
		"context":      map[string]any{"language": "english", "country_code": "US", "steam_realm": 1},
		"data_request": map[string]bool{"include_assets": true},
	})
	if err != nil {
		return "", err
	}
	var result struct {
		Response struct {
			Items []struct {
				AppID  uint32 `json:"appid"`
				Assets struct {
					CommunityIcon string `json:"community_icon"`
				} `json:"assets"`
			} `json:"store_items"`
		} `json:"response"`
	}
	if err := s.get(ctx, "/IStoreBrowseService/GetItems/v1/", url.Values{"input_json": {string(payload)}}, &result); err != nil {
		return "", err
	}
	for _, item := range result.Response.Items {
		if uint64(item.AppID) != n {
			continue
		}
		hash := strings.TrimSuffix(item.Assets.CommunityIcon, ".jpg")
		if validHex(hash, 40) {
			return strings.ToLower(hash), nil
		}
	}
	return "", errors.New("Steam did not provide a community icon hash")
}

func communityIconURLs(id, hash string) []string {
	if !validAppID(id) || !validHex(hash, 40) {
		return nil
	}
	path := "/community_assets/images/apps/" + id + "/" + hash + ".jpg"
	legacy := "/steamcommunity/public/images/apps/" + id + "/" + hash + ".jpg"
	return []string{
		"https://shared.fastly.steamstatic.com" + path,
		"https://shared.akamai.steamstatic.com" + path,
		"https://shared.cloudflare.steamstatic.com" + path,
		"https://cdn.cloudflare.steamstatic.com" + legacy,
		"https://cdn.akamai.steamstatic.com" + legacy,
		"https://media.steampowered.com" + legacy,
	}
}

func (s *SteamClient) fetchIcon(ctx context.Context, dir, id, hash string, preferMetadata bool) (string, error) {
	if !validAppID(id) {
		return "", errors.New("Invalid App ID")
	}
	path := filepath.Join(dir, "icons", id+".jpg")
	var last error
	tried := map[string]bool{}
	try := func(value string) bool {
		for _, address := range communityIconURLs(id, value) {
			if ctx.Err() != nil {
				return false
			}
			if tried[address] {
				continue
			}
			tried[address] = true
			if err := s.downloadSquare(ctx, address, path); err == nil {
				return true
			} else {
				last = err
			}
		}
		return false
	}
	if urls := communityIconURLs(id, hash); !preferMetadata && len(urls) > 0 {
		tried[urls[0]] = true
		if err := s.downloadSquare(ctx, urls[0], path); err == nil {
			return hash, nil
		} else {
			last = err
		}
	}
	resolved, err := s.storeIconHash(ctx, id)
	if err == nil && try(resolved) {
		return resolved, nil
	}
	if try(hash) {
		return hash, nil
	}
	if last != nil {
		return "", fmt.Errorf("Community icon unavailable: %w", last)
	}
	if err != nil {
		return "", fmt.Errorf("Community icon unavailable: %w", err)
	}
	return "", errors.New("Community icon unavailable")
}

func avatarURL(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.User != nil || u.Port() != "" || u.Hostname() == "" {
		return false
	}
	host := strings.ToLower(u.Hostname())
	return host == "steamcdn-a.akamaihd.net" || host == "avatars.steamstatic.com" || strings.HasSuffix(host, ".steamstatic.com")
}

func avatarKey(p steamProfile) string {
	if validHex(p.AvatarHash, 40) {
		return strings.ToLower(p.AvatarHash)
	}
	raw := p.AvatarMedium
	if raw == "" {
		raw = p.Avatar
	}
	if raw == "" {
		raw = p.AvatarFull
	}
	if raw == "" {
		return ""
	}
	digest := sha256.Sum256([]byte(raw))
	return hex.EncodeToString(digest[:])
}

func (a *App) refreshProfile(c Config) {
	if c.APIKey == "" {
		return
	}
	a.profileMu.Lock()
	defer a.profileMu.Unlock()
	ctx, cancel := context.WithTimeout(a.ctx, 25*time.Second)
	defer cancel()
	p, err := a.steam.profile(ctx, c)
	if err != nil {
		return
	}
	key := avatarKey(p)
	path := filepath.Join(a.dir, "avatar.jpg")
	a.mu.Lock()
	changed := false
	if a.config != nil && a.config.APIKey != "" && p.Name != "" && a.config.SteamName != p.Name {
		next := *a.config
		next.SteamName = p.Name
		if err := saveConfig(a.dir, &next, false); err != nil {
			log.Print("Could not save refreshed Steam profile name: ", err)
		} else {
			a.config = &next
			changed = true
		}
	}
	if p.Created > 0 && p.Created <= time.Now().Unix() {
		created := timestamp(time.Unix(p.Created, 0))
		if a.db.AccountCreated != created {
			a.db.AccountCreated = created
			changed = true
		}
	}
	cached := key != "" && a.db.AvatarHash == key && validCachedIcon(path)
	a.mu.Unlock()
	downloaded := false
	if !cached && key != "" {
		for _, address := range []string{p.AvatarMedium, p.Avatar, p.AvatarFull} {
			if avatarURL(address) && a.steam.downloadSquare(ctx, address, path) == nil {
				downloaded = true
				break
			}
		}
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if downloaded {
		a.db.AvatarHash = key
		changed = true
	}
	if changed {
		a.artworkRevision++
		if err := a.saveLocked(); err != nil {
			log.Print("Profile checkpoint failed: ", err)
		}
	}
}

func (a *App) serveIcon(w http.ResponseWriter, r *http.Request, s Session) {
	name := r.PathValue("file")
	if !strings.HasSuffix(name, ".jpg") || !validAppID(strings.TrimSuffix(name, ".jpg")) {
		http.NotFound(w, r)
		return
	}
	path := filepath.Join(a.dir, "icons", name)
	if !validCachedIcon(path) {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Cache-Control", "private, no-cache")
	http.ServeFile(w, r, path)
}

func (a *App) serveAvatar(w http.ResponseWriter, r *http.Request, s Session) {
	path := filepath.Join(a.dir, "avatar.jpg")
	if !validCachedIcon(path) {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Cache-Control", "private, no-cache")
	http.ServeFile(w, r, path)
}
