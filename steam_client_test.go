package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

func TestErrorRedaction(t *testing.T) {
	key := strings.Repeat("A", 32)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(403)
		fmt.Fprintf(w, "<p>Private profile %s 76561198000000000 https://example.com/?key=%s</p>", key, key)
	}))
	defer server.Close()
	s := &SteamClient{base: server.URL, client: server.Client()}
	var result any
	e := s.get(context.Background(), "/test/", url.Values{"key": {key}}, &result)
	if !forbidden(e) || strings.Contains(e.Error(), key) || strings.Contains(e.Error(), "76561198000000000") || !strings.Contains(e.Error(), "Private profile") {
		t.Fatal(e)
	}
}

func TestBatchProgressValidation(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/IPlayerService/GetAchievementsProgress/v1/" {
			t.Error("Unexpected endpoint", r.URL.Path)
		}
		var input struct {
			SteamID string   `json:"steamid"`
			AppIDs  []uint32 `json:"appids"`
		}
		if r.Method != http.MethodPost || r.URL.RawQuery != "" || r.Header.Get("Content-Type") != "application/x-www-form-urlencoded" || r.PostFormValue("key") != testAPIKey {
			t.Error("Expected form-encoded POST with key in request body")
		}
		if err := json.Unmarshal([]byte(r.PostFormValue("input_json")), &input); err != nil || input.SteamID != "76561198000000000" || len(input.AppIDs) != 4 {
			t.Errorf("Unexpected batch input: %+v, %v", input, err)
		}
		fmt.Fprint(w, `{"response":{"achievement_progress":[{"appid":101,"total":64},{"appid":102,"unlocked":2,"total":10},{"appid":103,"unlocked":5,"total":2},{"appid":999,"total":1}]}}`)
	}))
	defer server.Close()
	s := &SteamClient{base: server.URL, client: server.Client()}
	out, err := s.achievementProgress(context.Background(), Config{APIKey: testAPIKey, SteamID: "76561198000000000"}, []string{"101", "102", "103", "104"})
	if err != nil || len(out) != 2 || out["101"] != (AchievementProgress{0, 64}) || out["102"] != (AchievementProgress{2, 10}) {
		t.Fatalf("Unexpected hints: %+v, %v", out, err)
	}
	if _, ok := out["104"]; ok {
		t.Fatal("Missing result interpreted as zero")
	}
}

func TestExpandedLibraryFallbackAndStoreMetadata(t *testing.T) {
	ownedCalls := atomic.Int32{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/IPlayerService/GetOwnedGames/v1/":
			ownedCalls.Add(1)
			if r.URL.Query().Get("include_all_free_games") != "" {
				w.WriteHeader(400)
				return
			}
			fmt.Fprint(w, `{"response":{"game_count":1,"games":[{"appid":101,"name":"Example"}]}}`)
		case "/ISteamUserStats/GetSchemaForGame/v2/":
			fmt.Fprint(w, `{"game":{}}`)
		case "/api/appdetails":
			if r.URL.Query().Get("key") != "" || r.URL.Query().Get("steamid") != "" || r.URL.Query().Get("appids") != "101" {
				t.Error("Private credentials in public store request")
				w.WriteHeader(400)
				return
			}
			fmt.Fprint(w, `{"101":{"success":true,"data":{"name":"Store title"}}}`)
		default:
			w.WriteHeader(404)
		}
	}))
	defer server.Close()
	s := &SteamClient{base: server.URL, storeBase: server.URL, client: server.Client()}
	c := Config{APIKey: strings.Repeat("a", 32), SteamID: "76561198000000000"}
	games, err := s.owned(context.Background(), c)
	if err != nil || len(games) != 1 || ownedCalls.Load() != 2 {
		t.Fatalf("Fallback failed: %+v, %v", games, err)
	}
	name, err := s.gameName(context.Background(), c, "101")
	if err != nil || name != "Store title" {
		t.Fatalf("Store metadata failed: %q, %v", name, err)
	}
}

func TestHistoryDiscoveryAndManualMetadata(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/IPlayerService/GetOwnedGames/v1/":
			if r.URL.Query().Get("include_all_free_games") != "1" || r.URL.Query().Get("include_family_licenses") != "1" {
				t.Error("Expanded discovery parameters missing")
			}
			fmt.Fprint(w, `{"response":{"game_count":1,"games":[{"appid":101,"name":"Steam name","has_community_visible_stats":true}]}}`)
		case "/IPlayerService/ClientGetLastPlayedTimes/v1/":
			fmt.Fprint(w, `{"response":{"games":[{"appid":101},{"appid":380,"playtime_forever":120}]}}`)
		case "/IPlayerService/GetAchievementsProgress/v1/":
			w.WriteHeader(403)
		case "/IPlayerService/GetGameAchievements/v1/":
			fmt.Fprint(w, `{"response":{"schema_hash":10,"achievements":[{"internal_name":"a","internal_key":1}]}}`)
		case "/IPlayerService/GetUserAchievements/v1/":
			fmt.Fprint(w, `{"response":{"schema_hash":10,"achievements":[{"internal_key":1,"unlocked":true,"unlock_time":1767225600}]}}`)
		case "/ISteamUserStats/GetGlobalAchievementPercentagesForApp/v2/":
			fmt.Fprint(w, `{"achievementpercentages":{"achievements":[{"name":"a"}]}}`)
		case "/ISteamUserStats/GetSchemaForGame/v2/":
			fmt.Fprint(w, `{"game":{"gameName":"Half-Life 2: Episode One","availableGameStats":{"achievements":[{"name":"a"}]}}}`)
		default:
			w.WriteHeader(404)
		}
	}))
	defer server.Close()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	a, err := newApp(ctx, t.TempDir(), &SteamClient{base: server.URL, client: server.Client()})
	if err != nil {
		t.Fatal(err)
	}
	a.config = &Config{SteamID: "76561198000000000", APIKey: strings.Repeat("a", 32), TimeZone: "UTC"}
	a.db.Games["101"] = Game{Name: "Custom name", NameOverride: true, Tracked: true}
	for _, id := range []string{"101", "380"} {
		if err := os.WriteFile(filepath.Join(a.dir, "icons", id+".jpg"), testJPEG(t, 32, 32), 0600); err != nil {
			t.Fatal(err)
		}
	}
	a.syncState = SyncState{Running: true}
	a.runSync(*a.config, "")
	if st := a.syncSnapshot(); st.Done != 2 || st.WithAchievements != 2 || st.Errors != 0 {
		t.Fatalf("Bad summary: %+v", st)
	}
	if g := a.db.Games["380"]; g.Name != "Half-Life 2: Episode One" || g.Discovery != "play history" || !g.Complete() || !g.Tracked {
		t.Fatalf("Missing historical app: %+v", g)
	}
	if a.db.Games["101"].Name != "Custom name" {
		t.Fatal("Custom title overwritten by library metadata")
	}
}
