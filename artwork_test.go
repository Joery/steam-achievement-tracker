package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"image"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestArtworkQueueCachedIcon(t *testing.T) {
	a, err := newApp(context.Background(), t.TempDir(), newSteamClient())
	if err != nil {
		t.Fatal(err)
	}
	a.db.Games["123"] = Game{Name: "Cached", Tracked: true, IconAttempt: "2026-01-01T00:00:00Z"}
	if err = os.WriteFile(filepath.Join(a.dir, "icons", "123.jpg"), testJPEG(t, 32, 32), 0600); err != nil {
		t.Fatal(err)
	}
	a.queueIcon("123", false)
	a.mu.Lock()
	defer a.mu.Unlock()
	if len(a.iconPending) != 0 {
		t.Fatal("Cached icon queued")
	}
}

func TestIconCommunityHashAndSquareCache(t *testing.T) {
	hash := strings.Repeat("a", 40)
	landscape, square := testJPEG(t, 184, 69), testJPEG(t, 184, 184)
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "icons"), 0700); err != nil {
		t.Fatal(err)
	}
	var metadataCalls, artworkCalls int
	client := &SteamClient{base: "https://api.steampowered.com", client: &http.Client{Transport: testTransport(func(r *http.Request) (*http.Response, error) {
		if r.URL.Host == "api.steampowered.com" {
			metadataCalls++
			if r.URL.Path != "/IStoreBrowseService/GetItems/v1/" || r.URL.Query().Get("key") != "" || !strings.Contains(r.URL.Query().Get("input_json"), `"appid":5401810`) {
				t.Errorf("Unexpected metadata request %s", r.URL.Path)
			}
			return testResponse(r, 200, []byte(fmt.Sprintf(`{"response":{"store_items":[{"appid":5401810,"assets":{"community_icon":"%s.jpg"}}]}}`, hash))), nil
		}
		artworkCalls++
		if r.URL.Path != "/community_assets/images/apps/5401810/"+hash+".jpg" || r.URL.RawQuery != "" {
			t.Errorf("Not a community icon request: %s", r.URL.Path)
		}
		if artworkCalls == 1 {
			return testResponse(r, 200, landscape), nil
		}
		return testResponse(r, 200, square), nil
	})}}
	got, err := client.fetchIcon(context.Background(), dir, "5401810", "", false)
	path := filepath.Join(dir, "icons", "5401810.jpg")
	if err != nil || got != hash || !validCachedIcon(path) || metadataCalls != 1 || artworkCalls != 2 {
		t.Fatalf("Icon hash=%q, Error=%v, Metadata=%d, Artwork=%d", got, err, metadataCalls, artworkCalls)
	}
	got, err = client.fetchIcon(context.Background(), dir, "5401810", hash, true)
	if err != nil || got != hash || metadataCalls != 2 {
		t.Fatalf("Refresh failed: %s %v", got, err)
	}
	if err := os.WriteFile(path, landscape, 0600); err != nil {
		t.Fatal(err)
	}
	if err := writeJSON(filepath.Join(dir, "games.json"), Database{Version: 1, Games: map[string]Game{"5401810": {Tracked: true, IconAttempt: "2026-01-01T00:00:00Z"}}}, false); err != nil {
		t.Fatal(err)
	}
	credentialFixture(t, dir, false)
	app, err := newApp(context.Background(), dir, client)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) || app.db.Games["5401810"].IconAttempt != "" {
		t.Fatalf("Old banner not invalidated: %v", err)
	}
}

func TestProfileCacheAndPrivateCreationFallback(t *testing.T) {
	dir := t.TempDir()
	hash := strings.Repeat("b", 40)
	square := testJPEG(t, 64, 64)
	var omit atomic.Bool
	var avatarCalls int
	s := &SteamClient{base: "https://api.steampowered.com", client: &http.Client{Transport: testTransport(func(r *http.Request) (*http.Response, error) {
		if r.URL.Host == "api.steampowered.com" {
			creation := `,"timecreated":1546300800`
			if omit.Load() {
				creation = ""
			}
			return testResponse(r, 200, []byte(fmt.Sprintf(`{"response":{"players":[{"steamid":"76561198000000000","personaname":"Test Account","avatarhash":"%s","avatarmedium":"https://avatars.steamstatic.com/%s_medium.jpg"%s}]}}`, hash, hash, creation))), nil
		}
		if r.URL.Host != "avatars.steamstatic.com" || r.URL.RawQuery != "" {
			t.Errorf("Unexpected avatar request: %s", r.URL.Host)
		}
		avatarCalls++
		return testResponse(r, 200, square), nil
	})}}
	a, err := newApp(context.Background(), dir, s)
	if err != nil {
		t.Fatal(err)
	}
	a.config = &Config{Version: configSchema, SteamID: "76561198000000000", TimeZone: "UTC", APIKey: strings.Repeat("a", 32), PasswordHash: strings.Repeat("b", 64), PasswordSalt: strings.Repeat("c", 64)}
	if err := saveConfig(dir, a.config, true); err != nil {
		t.Fatal(err)
	}
	a.refreshProfile(*a.config)
	if a.config.SteamName != "Test Account" || a.db.AccountCreated != "2019-01-01T00:00:00Z" || a.db.AvatarHash != hash || !validCachedIcon(filepath.Join(dir, "avatar.jpg")) || avatarCalls != 1 {
		t.Fatalf("Profile: %+v", a.db)
	}
	if persisted, legacy, err := loadConfig(dir); err != nil || legacy || persisted.SteamName != "Test Account" {
		t.Fatal("Profile name was not persisted", err)
	}
	omit.Store(true)
	a.refreshProfile(*a.config)
	if a.db.AccountCreated != "2019-01-01T00:00:00Z" || avatarCalls != 1 {
		t.Fatal("Cached creation/avatar should survive omitted private fields")
	}
	if avatarURL("http://avatars.steamstatic.com/a.jpg") || avatarURL("https://steamstatic.com.evil.example/a.jpg") || avatarURL("https://localhost/a.jpg") {
		t.Fatal("Unsafe avatar URL accepted")
	}
	h := a.router()
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("GET", "/avatar.jpg", nil))
	if w.Code != 303 {
		t.Fatal("Private avatar served anonymously", w.Code)
	}
	a.sessions["test"] = Session{CSRF: "csrf", Expires: time.Now().Add(time.Hour)}
	r := httptest.NewRequest("GET", "/avatar.jpg", nil)
	r.AddCookie(&http.Cookie{Name: "sat_session", Value: "test"})
	w = httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != 200 || w.Header().Get("Content-Type") != "image/jpeg" {
		t.Fatal("Avatar not served", w.Code)
	}
}

func TestCombinedGameAndIconRefresh(t *testing.T) {
	libraryHash := strings.Repeat("a", 40)
	nextHash := strings.Repeat("b", 40)
	storeHash := strings.Repeat("c", 40)
	square := testJPEG(t, 64, 64)
	var personalCalls, metadataCalls, artworkCalls atomic.Int32
	var changed, failIcon atomic.Bool
	client := &SteamClient{base: "https://api.steampowered.com", client: &http.Client{Transport: testTransport(func(r *http.Request) (*http.Response, error) {
		want := http.MethodGet
		if r.URL.Path == "/IPlayerService/GetAchievementsProgress/v1/" {
			want = http.MethodPost
		}
		if r.Method != want {
			t.Errorf("Unexpected request method: %s", r.Method)
		}
		if r.URL.Host != "api.steampowered.com" {
			artworkCalls.Add(1)
			if r.URL.RawQuery != "" {
				t.Error("Unexpected query on icon request")
			}
			if failIcon.Load() {
				return testResponse(r, 404, nil), nil
			}
			return testResponse(r, 200, square), nil
		}
		var body string
		switch r.URL.Path {
		case "/ISteamUser/GetPlayerSummaries/v2/":
			body = `{"response":{"players":[{"steamid":"76561198000000000","personaname":"Example"}]}}`
		case "/IPlayerService/GetOwnedGames/v1/":
			hash := libraryHash
			if changed.Load() {
				hash = nextHash
			}
			body = fmt.Sprintf(`{"response":{"game_count":1,"games":[{"appid":101,"name":"Example game","img_icon_url":"%s","has_community_visible_stats":true}]}}`, hash)
		case "/IPlayerService/GetAchievementsProgress/v1/":
			body = `{"response":{"achievement_progress":[{"appid":101,"unlocked":1,"total":2}]}}`
		case "/IPlayerService/GetGameAchievements/v1/":
			body = `{"response":{"schema_hash":1,"achievements":[{"internal_name":"a","internal_key":1},{"internal_name":"b","internal_key":2}]}}`
		case "/IPlayerService/GetUserAchievements/v1/":
			personalCalls.Add(1)
			body = `{"response":{"schema_hash":1,"achievements":[{"internal_key":1,"unlocked":true,"unlock_time":1767225600}]}}`
		case "/IStoreBrowseService/GetItems/v1/":
			metadataCalls.Add(1)
			body = fmt.Sprintf(`{"response":{"store_items":[{"appid":101,"assets":{"community_icon":"%s.jpg"}}]}}`, storeHash)
		default:
			return testResponse(r, 404, nil), nil
		}
		return testResponse(r, 200, []byte(body)), nil
	})}}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	a, err := newApp(ctx, t.TempDir(), client)
	if err != nil {
		t.Fatal(err)
	}
	a.config = &Config{SteamID: "76561198000000000", SteamName: "Example", TimeZone: "UTC", APIKey: testAPIKey}
	a.sessions["test"] = Session{CSRF: "csrf", Expires: time.Now().Add(time.Hour)}
	a.db.LastSync = "2026-01-01T00:00:00Z"
	a.db.LastSummary = "Previous full sync"
	a.db.Games["101"] = Game{Name: "Example game", Tracked: true, IconHash: libraryHash, IconAttempt: "2026-01-01T00:00:00Z"}
	path := filepath.Join(a.dir, "icons", "101.jpg")
	if err := os.WriteFile(path, testJPEG(t, 32, 32), 0600); err != nil {
		t.Fatal(err)
	}
	h := a.router()
	wait := func() {
		t.Helper()
		waitFor(t, func() bool {
			s := a.syncSnapshot()
			return !s.Running && s.ArtworkPending == 0
		})
	}
	refresh := func() {
		t.Helper()
		req := httptest.NewRequest("POST", "/sync", strings.NewReader("csrf=csrf&id=101"))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.AddCookie(&http.Cookie{Name: "sat_session", Value: "test"})
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		if w.Code != http.StatusSeeOther {
			t.Fatal("Combined refresh failed", w.Code, w.Body.String())
		}
		wait()
	}
	refresh()
	a.mu.Lock()
	g := a.db.Games["101"]
	a.mu.Unlock()
	if !g.Known || g.MyTotal != 1 || g.GameTotal != 2 || g.LastAchievement != "2026-01-01T00:00:00Z" || g.IconHash != libraryHash || g.IconAttempt == "2026-01-01T00:00:00Z" || g.IconError != "" || personalCalls.Load() != 1 || metadataCalls.Load() != 1 || artworkCalls.Load() != 1 {
		t.Fatalf("Combined refresh did not update both achievements and icon: %+v", g)
	}
	refreshed, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	imageConfig, _, err := image.DecodeConfig(bytes.NewReader(refreshed))
	if err != nil || imageConfig.Width != 64 || imageConfig.Height != 64 {
		t.Fatal("Valid cached icon was not replaced", err)
	}
	req := httptest.NewRequest("GET", "/api/sync", nil)
	req.AddCookie(&http.Cookie{Name: "sat_session", Value: "test"})
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	var state SyncState
	if err := json.Unmarshal(w.Body.Bytes(), &state); err != nil || w.Code != http.StatusOK || state.LastSync != "01/01/2026 00:00:00" || state.FullSummary != "Previous full sync" || !state.Individual || state.ArtworkRevision == 0 {
		t.Fatal("Individual refresh lost full-sync state", state, err)
	}
	if !a.startSync("") {
		t.Fatal("Full sync did not start")
	}
	wait()
	if metadataCalls.Load() != 1 || artworkCalls.Load() != 1 || personalCalls.Load() != 2 {
		t.Fatal("Full scan unnecessarily refreshed the cached icon")
	}
	changed.Store(true)
	failIcon.Store(true)
	if !a.startSync("") {
		t.Fatal("Full sync did not start")
	}
	wait()
	a.mu.Lock()
	g = a.db.Games["101"]
	a.mu.Unlock()
	after, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(after, refreshed) || g.IconError == "" || g.IconHash != nextHash || metadataCalls.Load() != 2 {
		t.Fatal("Failed icon refresh removed the cached image or lost error state", err)
	}
	a.queueIcon("101", false)
	if a.syncSnapshot().ArtworkPending != 0 {
		t.Fatal("Automatic retry ignored the icon cooldown")
	}
	calls := artworkCalls.Load()
	failIcon.Store(false)
	refresh()
	a.mu.Lock()
	g = a.db.Games["101"]
	a.mu.Unlock()
	if g.IconError != "" || g.IconHash != nextHash || metadataCalls.Load() != 3 || artworkCalls.Load() != calls+1 || personalCalls.Load() != 4 {
		t.Fatal("Manual refresh did not bypass the cooldown or clear the icon error")
	}
}
