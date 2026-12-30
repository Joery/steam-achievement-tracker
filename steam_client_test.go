package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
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

func TestResolveSteamProfile(t *testing.T) {
	const id = "76561198000000000"
	tests := []struct {
		name, input string
		vanity      bool
		found       bool
	}{
		{"SteamID", " " + id + " ", false, true},
		{"NumericProfile", "https://steamcommunity.com/profiles/" + id + "/", false, true},
		{"VanityProfile", "steamcommunity.com/id/example/", true, true},
		{"UnknownName", "https://steamcommunity.com/id/unknown", true, false},
		{"InvalidResolvedID", "https://steamcommunity.com/id/bad", true, false},
		{"OtherHost", "https://example.net/id/example", false, false},
		{"MissingName", "https://steamcommunity.com/id/", false, false},
		{"InvalidNumericID", "steamcommunity.com/profiles/123", false, false},
		{"ExtraPath", "steamcommunity.com/id/example/games", false, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var vanityCalled, profileCalled bool
			client := &http.Client{Transport: testTransport(func(r *http.Request) (*http.Response, error) {
				query := r.URL.Query()
				if r.Method != http.MethodGet || query.Get("key") != testAPIKey {
					t.Error("Invalid profile request")
				}
				var body string
				switch r.URL.Path {
				case "/ISteamUser/ResolveVanityURL/v1/":
					if vanityCalled {
						t.Fatal("Unexpected second vanity lookup")
					}
					vanityCalled = true
					switch query.Get("vanityurl") {
					case "unknown":
						body = `{"response":{"success":42}}`
					case "bad":
						body = `{"response":{"success":1,"steamid":"123"}}`
					case "example":
						body = `{"response":{"success":1,"steamid":"76561198000000000"}}`
					default:
						t.Error("Unexpected vanity name")
					}
				case "/ISteamUser/GetPlayerSummaries/v2/":
					if profileCalled {
						t.Fatal("Unexpected second profile lookup")
					}
					profileCalled = true
					if query.Get("steamids") != id {
						t.Error("Incorrect resolved Steam ID")
					}
					body = `{"response":{"players":[{"steamid":"76561198000000000","personaname":"Example"}]}}`
				default:
					t.Error("Unexpected endpoint", r.URL.Path)
				}
				return testResponse(r, http.StatusOK, []byte(body)), nil
			})}
			steam := &SteamClient{base: "https://steam.invalid", client: client}
			got, name, err := steam.resolve(context.Background(), testAPIKey, tt.input)
			if (err == nil) != tt.found || tt.found && (got != id || name != "Example") {
				t.Fatalf("Unexpected resolution: %q, %q, %v", got, name, err)
			}
			if vanityCalled != tt.vanity || profileCalled != tt.found {
				t.Fatalf("Unexpected requests: vanity=%t, profile=%t", vanityCalled, profileCalled)
			}
		})
	}
}

func TestSteamRateLimitCancellation(t *testing.T) {
	tests := []struct {
		name, retryAfter string
		pause            time.Duration
	}{
		{"Default", "", 5 * time.Second},
		{"Invalid", "later", 5 * time.Second},
		{"Seconds", "30", 30 * time.Second},
		{"Capped", "3600", 2 * time.Minute},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			calls := 0
			client := &http.Client{Transport: testTransport(func(r *http.Request) (*http.Response, error) {
				calls++
				response := testResponse(r, http.StatusTooManyRequests, nil)
				response.Header.Set("Retry-After", tt.retryAfter)
				cancel()
				return response, nil
			})}
			s := &SteamClient{base: "https://steam.invalid", client: client}
			before := time.Now()
			err := s.get(ctx, "/example", url.Values{}, nil)
			after := time.Now()
			if !errors.Is(err, context.Canceled) || calls != 1 {
				t.Fatalf("Expected cancellation after one request, got %v after %d", err, calls)
			}
			if s.next.Before(before.Add(tt.pause)) || s.next.After(after.Add(tt.pause)) {
				t.Fatalf("Expected a pause of %v, got %v", tt.pause, s.next.Sub(before))
			}
		})
	}
}

func TestSteamBatchBoundary(t *testing.T) {
	ids := make([]string, 101)
	for i := range ids {
		ids[i] = fmt.Sprint(i + 1)
	}
	calls := 0
	client := &http.Client{Transport: testTransport(func(r *http.Request) (*http.Response, error) {
		calls++
		var input struct {
			IDs []uint32 `json:"appids"`
		}
		if err := json.Unmarshal([]byte(r.PostFormValue("input_json")), &input); err != nil {
			t.Fatal(err)
		}
		if calls == 1 {
			if len(input.IDs) != 100 || input.IDs[0] != 1 || input.IDs[99] != 100 {
				t.Fatalf("Unexpected first batch: %v", input.IDs)
			}
			body := `{"response":{"achievement_progress":[{"appid":1,"total":3},{"appid":2,"total":2},{"appid":2,"total":1},{"appid":101,"total":9}]}}`
			return testResponse(r, http.StatusOK, []byte(body)), nil
		}
		if len(input.IDs) != 1 || input.IDs[0] != 101 {
			t.Fatalf("Unexpected second batch: %v", input.IDs)
		}
		return testResponse(r, http.StatusForbidden, nil), nil
	})}
	s := &SteamClient{base: "https://steam.invalid", client: client}
	hints, err := s.achievementProgress(context.Background(), Config{APIKey: testAPIKey}, ids)
	if !forbidden(err) || calls != 2 || len(hints) != 1 || hints["1"].Total != 3 {
		t.Fatalf("Expected one valid hint and a second-batch failure, got %v, %v", hints, err)
	}
}

func TestLibraryResponseCompleteness(t *testing.T) {
	for _, raw := range []string{
		`{"response":{"game_count":3}}`,
		`{"response":{"game_count":2,"games":[{"appid":101}]}}`,
		`{"response":{"game_count":1,"games":[{}]}}`,
		`{"response":{"games":[{"appid":101},{"appid":101}]}}`,
	} {
		client := fixtureSteamClient(map[string]string{"GetOwnedGames": raw})
		if _, err := client.owned(context.Background(), Config{}); err == nil {
			t.Fatal("Incomplete library accepted", raw)
		}
	}
	a, _, _ := newRouteTestApp(t)
	a.steam = fixtureSteamClient(map[string]string{"GetOwnedGames": `{"response":{"game_count":3}}`})
	const last = "2026-01-01T00:00:00Z"
	a.db.LastSync = last
	a.runSync(*a.config, "")
	if a.db.LastSync != last || !a.syncState.Warning || a.db.LastCounts != nil {
		t.Fatal("Incomplete response advanced the full sync", a.db)
	}
	client := fixtureSteamClient(map[string]string{"GetOwnedGames": `{"response":{"game_count":0}}`})
	if games, err := client.owned(context.Background(), Config{}); err != nil || len(games) != 0 {
		t.Fatal("Empty library rejected", games, err)
	}
}
