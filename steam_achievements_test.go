package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestFallbackPartialCounts(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/ISteamUserStats/GetGlobalAchievementPercentagesForApp/v2/":
			fmt.Fprint(w, `{"achievementpercentages":{"achievements":[{"name":"a"}]}}`)
		case "/ISteamUserStats/GetSchemaForGame/v2/":
			fmt.Fprint(w, `{"game":{"gameName":"Unplayed Game","availableGameStats":{"achievements":[{"name":"a"},{"name":"b"}]}}}`)
		default:
			w.WriteHeader(400)
		}
	}))
	defer server.Close()
	s := &SteamClient{base: server.URL, client: server.Client()}
	g, e := s.fallbackAchievementStats(context.Background(), Config{}, "123", Game{})
	if e == nil || !g.HasTotal() || g.GameTotal != 2 || g.HasUnlocked() || g.Complete() {
		t.Fatalf("Unexpected partial stats: %+v, %v", g, e)
	}
}

func TestCompletionLifecycle(t *testing.T) {
	var stage atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("cachebuster") == "" {
			t.Error("Missing cachebuster")
		}
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/ISteamUserStats/GetGlobalAchievementPercentagesForApp/v2/":
			fmt.Fprint(w, `{"achievementpercentages":{"achievements":[{"name":"a"}]}}`)
		case "/ISteamUserStats/GetSchemaForGame/v2/":
			if stage.Load() == 0 {
				fmt.Fprint(w, `{"game":{"gameName":"Test","availableGameStats":{"achievements":[{"name":"a"}]}}}`)
			} else {
				fmt.Fprint(w, `{"game":{"gameName":"Test","availableGameStats":{"achievements":[{"name":"a"},{"name":"b"}]}}}`)
			}
		case "/ISteamUserStats/GetPlayerAchievements/v1/":
			switch stage.Load() {
			case 0, 1:
				fmt.Fprint(w, `{"playerstats":{"success":true,"achievements":[{"apiname":"a","achieved":1,"unlocktime":1735689600}]}}`)
			case 2:
				fmt.Fprint(w, `{"playerstats":{"success":true,"achievements":[{"apiname":"a","achieved":1,"unlocktime":1735689600},{"apiname":"b","achieved":1,"unlocktime":1767225600}]}}`)
			default:
				w.WriteHeader(403)
			}
		default:
			t.Error("Unexpected path", r.URL.Path)
			w.WriteHeader(404)
		}
	}))
	defer server.Close()
	s := &SteamClient{base: server.URL, client: server.Client()}
	c := Config{APIKey: "test", SteamID: "76561198000000000"}
	ctx := context.Background()
	g, e := s.fallbackAchievementStats(ctx, c, "123", Game{})
	if e != nil || !g.Complete() || !g.Tracked || !g.EverCompleted || g.GameTotal != 1 || g.LastCompleted != "2025-01-01T00:00:00Z" {
		t.Fatalf("Initial: %+v %v", g, e)
	}
	stage.Store(1)
	g, e = s.fallbackAchievementStats(ctx, c, "123", g)
	if e != nil || g.Status() != "Recomplete" || g.GameTotal != 2 || g.MyTotal != 1 || g.LastCompleted != "2025-01-01T00:00:00Z" {
		t.Fatalf("Reopened: %+v %v", g, e)
	}
	stage.Store(2)
	g, e = s.fallbackAchievementStats(ctx, c, "123", g)
	if e != nil || !g.Complete() || g.LastCompleted != "2026-01-01T00:00:00Z" {
		t.Fatalf("Recompleted: %+v %v", g, e)
	}
	stage.Store(3)
	prior := g
	g, e = s.fallbackAchievementStats(ctx, c, "123", g)
	if e == nil || g.GameTotal != prior.GameTotal || g.MyTotal != prior.MyTotal {
		t.Fatalf("Failure not preserved: %+v %v", g, e)
	}
}

func TestUnavailablePersonalAchievements(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/ISteamUserStats/GetGlobalAchievementPercentagesForApp/v2/":
			fmt.Fprint(w, `{"achievementpercentages":{"achievements":[{"name":"a"}]}}`)
		case "/ISteamUserStats/GetSchemaForGame/v2/":
			fmt.Fprint(w, `{"game":{"gameName":"Unplayed Game","availableGameStats":{"achievements":[{"name":"a"},{"name":"b"}]}}}`)
		default:
			w.WriteHeader(400)
		}
	}))
	defer server.Close()
	s := &SteamClient{base: server.URL, client: server.Client()}
	g, e := s.fallbackAchievementStats(context.Background(), Config{}, "123", Game{})
	if e == nil || !g.HasTotal() || g.GameTotal != 2 || g.HasUnlocked() || g.Complete() {
		t.Fatalf("Unexpected partial stats: %+v, %v", g, e)
	}
	g.Tracked = true
	var out strings.Builder
	if e = exportCSV(&out, Database{Games: map[string]Game{"123": g}}, time.UTC); e != nil {
		t.Fatal(e)
	}
	rows, e := parseCSV(strings.NewReader(out.String()))
	if e != nil || len(rows) != 1 || rows[0].MyKnown || !rows[0].TotalKnown || rows[0].Total != 2 {
		t.Fatalf("Partial count roundtrip: %v %v", rows, e)
	}
}

func TestModernPrivateGroupsAndStrictCounts(t *testing.T) {
	var stage atomic.Int32
	fallbackCalls := atomic.Int32{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/IPlayerService/GetGameAchievements/v1/":
			if !strings.Contains(r.URL.Query().Get("input_json"), `"appid":123`) {
				t.Error("Missing service input")
			}
			fmt.Fprint(w, `{"response":{"schema_hash":20,"schema_version":1,"achievements":[{"internal_name":"base-a","internal_key":1,"groupid":0},{"internal_name":"base-b","internal_key":2,"groupid":0},{"internal_name":"dlc-a","internal_key":3,"groupid":7}],"groups":[{"groupid":0,"localized_name":"Base Game","total_achievements":2},{"groupid":7,"localized_name":"DLC","dlcappid":456,"total_achievements":1}]}}`)
		case "/IPlayerService/GetUserAchievements/v1/":
			if stage.Load() == 2 {
				fmt.Fprint(w, `{"response":{"schema_hash":99,"achievements":[]}}`)
				return
			}
			if stage.Load() == 0 {
				fmt.Fprint(w, `{"response":{"schema_hash":20,"schema_version":1,"achievements":[{"internal_key":1,"unlocked":true,"unlock_time":1735689600},{"internal_key":2,"unlocked":true,"unlock_time":1735689600},{"internal_key":3,"unlocked":false}],"groups":[{"groupid":0,"is_achievable":true,"is_completed":true,"time_completed":1735689600},{"groupid":7,"is_achievable":false,"is_completed":false}]}}`)
			} else {
				fmt.Fprint(w, `{"response":{"schema_hash":20,"schema_version":1,"achievements":[{"internal_key":1,"unlocked":true,"unlock_time":1735689600},{"internal_key":2,"unlocked":true,"unlock_time":1735689600},{"internal_key":3,"unlocked":true,"unlock_time":1767225600}],"groups":[{"groupid":0,"is_achievable":true,"is_completed":true},{"groupid":7,"is_achievable":true,"is_completed":true}]}}`)
			}
		case "/ISteamUserStats/GetGlobalAchievementPercentagesForApp/v2/":
			fmt.Fprint(w, `{"achievementpercentages":{"achievements":[{"name":"base-a"},{"name":"base-b"},{"name":"dlc-a"}]}}`)
		case "/ISteamUserStats/GetSchemaForGame/v2/":
			fmt.Fprint(w, `{"game":{"gameName":"Example","availableGameStats":{"achievements":[{"name":"base-a"},{"name":"base-b"},{"name":"dlc-a"}]}}}`)
		case "/ISteamUserStats/GetPlayerAchievements/v1/":
			fallbackCalls.Add(1)
			w.WriteHeader(403)
			fmt.Fprint(w, "Private profile")
		default:
			w.WriteHeader(404)
		}
	}))
	defer server.Close()
	s := &SteamClient{base: server.URL, client: server.Client()}
	c := Config{SteamID: "76561198000000000", APIKey: strings.Repeat("a", 32)}
	old := Game{Name: "Example", Tracked: true, EverCompleted: true, LastCompleted: "2025-01-01"}
	g, e := s.achievementStats(context.Background(), c, "123", old, nil)
	official, _ := g.OfficialStatus()
	if e != nil || g.GameTotal != 3 || g.MyTotal != 2 || g.Complete() || official == nil || !*official || len(g.Sets) != 2 || g.Sets[0].LastCompleted != "2025-01-01T00:00:00Z" || fallbackCalls.Load() != 0 {
		t.Fatalf("Modern: %+v %v", g, e)
	}
	stage.Store(1)
	g, e = s.achievementStats(context.Background(), c, "123", g, nil)
	if e != nil || !g.Complete() || g.LastCompleted != "2026-01-01T00:00:00Z" {
		t.Fatalf("Completion: %+v %v", g, e)
	}
	stats, unknown := annualStats(Database{Games: map[string]Game{"123": g}}, time.UTC)
	if unknown != 0 || len(stats) != 2 || stats[0] != (YearStat{2026, 0, 1}) || stats[1] != (YearStat{2025, 1, 0}) {
		t.Fatalf("Set years %+v %d", stats, unknown)
	}
	stage.Store(2)
	prev := g
	g, e = s.achievementStats(context.Background(), c, "123", prev, nil)
	if !forbidden(e) || g.MyTotal != prev.MyTotal || fallbackCalls.Load() != 1 {
		t.Fatalf("Fallback failure: %+v %v", g, e)
	}
}

func TestNoAchievementsSkipsPersonalAndGlobal(t *testing.T) {
	calls := atomic.Int32{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if !strings.Contains(r.URL.Path, "GetSchemaForGame") {
			t.Error("Unexpected request", r.URL.Path)
		}
		fmt.Fprint(w, `{"game":{}}`)
	}))
	defer server.Close()
	s := &SteamClient{base: server.URL, client: server.Client()}
	g, e := s.fallbackAchievementStats(context.Background(), Config{}, "123", Game{})
	if e != nil || !g.Known || g.GameTotal != 0 || g.Tracked || calls.Load() != 1 {
		t.Fatalf("%+v %v", g, e)
	}
}

func TestPrimaryProviderPerGame(t *testing.T) {
	var userCalls, fallbackCalls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var input struct {
			AppID uint32 `json:"appid"`
		}
		_ = json.Unmarshal([]byte(r.URL.Query().Get("input_json")), &input)
		switch r.URL.Path {
		case "/IPlayerService/GetOwnedGames/v1/":
			fmt.Fprint(w, `{"response":{"game_count":3,"games":[{"appid":101,"name":"First","has_community_visible_stats":true},{"appid":102,"name":"Second","has_community_visible_stats":true},{"appid":103,"name":"Third","has_community_visible_stats":true}]}}`)
		case "/IPlayerService/GetGameAchievements/v1/":
			if input.AppID == 101 {
				w.WriteHeader(404)
				return
			}
			fmt.Fprint(w, `{"response":{"schema_hash":20,"achievements":[{"internal_name":"a","internal_key":1},{"internal_name":"b","internal_key":2}]}}`)
		case "/IPlayerService/GetUserAchievements/v1/":
			if input.AppID == 103 {
				fmt.Fprint(w, `{"response":{"schema_hash":20}}`)
				return
			}
			if userCalls.Add(1) == 1 {
				fmt.Fprint(w, `{"response":{"schema_hash":21,"achievements":[]}}`)
				return
			}
			fmt.Fprint(w, `{"response":{"schema_hash":20,"achievements":[{"internal_key":1,"unlocked":true,"unlock_time":1767225600}]}}`)
		case "/ISteamUserStats/GetSchemaForGame/v2/":
			fmt.Fprint(w, `{"game":{"availableGameStats":{"achievements":[{"name":"a"}]}}}`)
		case "/ISteamUserStats/GetGlobalAchievementPercentagesForApp/v2/":
			fmt.Fprint(w, `{"achievementpercentages":{"achievements":[{"name":"a"}]}}`)
		case "/ISteamUserStats/GetPlayerAchievements/v1/":
			fallbackCalls.Add(1)
			w.WriteHeader(403)
		default:
			w.WriteHeader(404)
		}
	}))
	defer server.Close()
	a, err := newApp(context.Background(), t.TempDir(), &SteamClient{base: server.URL, client: server.Client()})
	if err != nil {
		t.Fatal(err)
	}
	a.config = &Config{SteamID: "76561198000000000", TimeZone: "UTC", APIKey: strings.Repeat("a", 32)}
	a.runSync(*a.config, "")
	first, second := a.db.Games["101"], a.db.Games["102"]
	if first.Known || !strings.Contains(first.Error, "Modern:") || !strings.Contains(first.Error, "Fallback:") || !second.Known || second.MyTotal != 1 || second.GameTotal != 2 || userCalls.Load() != 2 || fallbackCalls.Load() != 1 || a.syncSnapshot().ZeroUnlocks != 1 {
		t.Fatalf("Primary provider: %+v %+v, calls %d/%d", first, second, userCalls.Load(), fallbackCalls.Load())
	}
}

func TestModernZeroUnlocksAndSafety(t *testing.T) {
	tests := []struct {
		name   string
		player string
		old    Game
		hint   *AchievementProgress
		ok     bool
	}{
		{name: "Omitted repeated field", player: `{"response":{"schema_hash":20,"schema_version":1}}`, ok: true},
		{name: "Empty repeated field", player: `{"response":{"schema_hash":20,"achievements":[]}}`, ok: true},
		{name: "Zero hint", player: `{"response":{"schema_hash":20}}`, hint: &AchievementProgress{Unlocked: 0, Total: 2}, ok: true},
		{name: "Positive hint protects unlocks", player: `{"response":{"schema_hash":20}}`, hint: &AchievementProgress{Unlocked: 1, Total: 2}},
		{name: "Historical count protected", player: `{"response":{"schema_hash":20}}`, old: Game{Known: true, MyTotal: 1, GameTotal: 2, LastAchievement: "2025-01-01"}},
		{name: "Empty object rejected", player: `{"response":{}}`},
		{name: "Missing hash rejected", player: `{"response":{"schema_version":1}}`},
		{name: "Mismatch rejected", player: `{"response":{"schema_hash":21}}`},
		{name: "Completed group contradiction", player: `{"response":{"schema_hash":20,"groups":[{"groupid":0,"is_completed":true}]}}`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fallbackCalls := atomic.Int32{}
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/IPlayerService/GetGameAchievements/v1/":
					fmt.Fprint(w, `{"response":{"schema_hash":20,"schema_version":1,"achievements":[{"internal_name":"a","internal_key":1},{"internal_name":"b","internal_key":2}]}}`)
				case "/IPlayerService/GetUserAchievements/v1/":
					fmt.Fprint(w, tt.player)
				case "/ISteamUserStats/GetSchemaForGame/v2/":
					fmt.Fprint(w, `{"game":{"availableGameStats":{"achievements":[{"name":"a"},{"name":"b"}]}}}`)
				case "/ISteamUserStats/GetGlobalAchievementPercentagesForApp/v2/":
					fmt.Fprint(w, `{"achievementpercentages":{"achievements":[{"name":"a"},{"name":"b"}]}}`)
				case "/ISteamUserStats/GetPlayerAchievements/v1/":
					fallbackCalls.Add(1)
					w.WriteHeader(403)
					fmt.Fprint(w, `{"playerstats":{"Error":"Profile is not public","success":false}}`)
				default:
					w.WriteHeader(404)
				}
			}))
			defer server.Close()
			s := &SteamClient{base: server.URL, client: server.Client()}
			g, err := s.achievementStats(context.Background(), Config{}, "123", tt.old, tt.hint)
			if tt.ok {
				if err != nil || !g.Known || g.MyTotal != 0 || g.GameTotal != 2 || g.Tracked || g.Complete() || fallbackCalls.Load() != 0 {
					t.Fatalf("Expected confirmed 0/2 without fallback call: %+v, %v", g, err)
				}
			} else if err == nil || !strings.Contains(err.Error(), "Modern:") || !strings.Contains(err.Error(), "Fallback:") || !forbidden(err) || g.MyTotal != tt.old.MyTotal {
				t.Fatalf("Expected both errors and preserved counts: %+v, %v", g, err)
			}
		})
	}
}

func TestVerifiedEmptySchemaWithBatchHint(t *testing.T) {
	calls := atomic.Int32{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.URL.Path != "/IPlayerService/GetGameAchievements/v1/" {
			t.Errorf("Unnecessary request: %s", r.URL.Path)
		}
		fmt.Fprint(w, `{"response":{"schema_hash":0,"achievements":[]}}`)
	}))
	defer server.Close()
	s := &SteamClient{base: server.URL, client: server.Client()}
	g, err := s.achievementStats(context.Background(), Config{}, "123", Game{}, &AchievementProgress{Total: 0})
	if err != nil || !g.Known || g.GameTotal != 0 || g.Tracked || calls.Load() != 1 {
		t.Fatalf("Expected confirmed empty schema: %+v, %v, calls=%d", g, err, calls.Load())
	}
}

func TestSteamCompletionAnyRecognizedSet(t *testing.T) {
	yes, no := true, false
	tests := []struct {
		label string
		sets  []AchievementSet
		want  *bool
		count string
	}{
		{"Base complete, DLC incomplete", []AchievementSet{{Base: true, OfficialComplete: &yes}, {OfficialComplete: &no}}, &yes, "1/2 sets"},
		{"DLC complete, base incomplete", []AchievementSet{{Base: true, OfficialComplete: &no}, {OfficialComplete: &yes}}, &yes, "1/2 sets"},
		{"All incomplete", []AchievementSet{{OfficialComplete: &no}, {OfficialComplete: &no}}, &no, "0/2 sets"},
		{"Single complete", []AchievementSet{{OfficialComplete: &yes}}, &yes, "1/1 set"},
		{"Missing flag", []AchievementSet{{OfficialComplete: &no}, {}}, nil, "—/2 sets"},
		{"Partial recognition", []AchievementSet{{OfficialComplete: &yes}, {}}, &yes, "1+/2 sets"},
		{"No set data", nil, nil, ""},
	}
	for _, tt := range tests {
		t.Run(tt.label, func(t *testing.T) {
			got, count := steamCompletion(tt.sets)
			if (got == nil) != (tt.want == nil) || (got != nil && *got != *tt.want) || count != tt.count {
				t.Fatalf("Status=%v count=%q, want %v %q", got, count, tt.want, tt.count)
			}
		})
	}
}

func TestAchievementProviderFallback(t *testing.T) {
	var primaryCalls, fallbackCalls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/IPlayerService/GetGameAchievements/v1/":
			primaryCalls.Add(1)
			w.WriteHeader(404)
		case "/ISteamUserStats/GetSchemaForGame/v2/":
			fmt.Fprint(w, `{"game":{"availableGameStats":{"achievements":[{"name":"a"}]}}}`)
		case "/ISteamUserStats/GetGlobalAchievementPercentagesForApp/v2/":
			fmt.Fprint(w, `{"achievementpercentages":{"achievements":[{"name":"a"}]}}`)
		case "/ISteamUserStats/GetPlayerAchievements/v1/":
			fallbackCalls.Add(1)
			fmt.Fprint(w, `{"playerstats":{"success":true,"achievements":[{"apiname":"a","achieved":1,"unlocktime":1767225600}]}}`)
		default:
			w.WriteHeader(404)
		}
	}))
	defer server.Close()
	s := &SteamClient{base: server.URL, client: server.Client()}
	g, err := s.achievementStats(context.Background(), Config{SteamID: "76561198000000000", APIKey: testAPIKey}, "101", Game{}, nil)
	if err != nil || !g.Complete() || !g.Tracked || !g.EverCompleted || g.LastCompleted != "2026-01-01T00:00:00Z" || primaryCalls.Load() != 1 || fallbackCalls.Load() != 1 {
		t.Fatalf("Fallback provider failed: %+v, %v", g, err)
	}
}

func TestSteamAvailability(t *testing.T) {
	tests := []struct {
		name, listing   string
		old             Game
		code            int
		want            string
		warning, failed bool
	}{
		{"Upcoming", `{"success":true,"data":{"name":"Atlantis","release_date":{"coming_soon":true}}}`, Game{}, 403, unreleased, false, false},
		{"HistoricalFirst", `{"success":false}`, Game{Discovery: "play history"}, 403, "", true, false},
		{"HistoricalConfirmed", `{"success":false}`, Game{Discovery: "play history", StoreMissing: true}, 403, appUnavailable, false, false},
		{"Manual", `{"success":false}`, Game{Discovery: "manual"}, 403, "", false, true},
		{"MissingField", `{}`, Game{Discovery: "play history", StoreMissing: true}, 403, "", false, true},
		{"Authentication", `{"success":false}`, Game{Discovery: "play history", StoreMissing: true}, 401, "", false, true},
		{"PreserveHistory", `{"success":false}`, Game{Discovery: "play history", StoreMissing: true, Known: true, GameTotal: 2, MyTotal: 2, LastAchievement: "2026-01-01"}, 403, "", false, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/api/appdetails":
					if r.URL.Query().Get("appids") != "260" || r.URL.Query().Get("key") != "" {
						t.Error("Unexpected Store query")
					}
					fmt.Fprintf(w, `{"260":%s}`, tt.listing)
				case "/IPlayerService/GetGameAchievements/v1/":
					fmt.Fprint(w, `{"response":{}}`)
				case "/ISteamUserStats/GetPlayerAchievements/v1/":
					w.WriteHeader(tt.code)
					fmt.Fprint(w, `{"playerstats":{"error":"Profile is not public","success":false}}`)
				default:
					w.WriteHeader(404)
				}
			}))
			defer server.Close()
			s := &SteamClient{base: server.URL, storeBase: server.URL, client: server.Client()}
			old := tt.old
			old.Name = "App 260"
			g, err := s.achievementStats(context.Background(), Config{}, "260", old, nil)
			if (err != nil) != tt.failed || g.Availability != tt.want || (g.Warning != "") != tt.warning || g.GameTotal != old.GameTotal || g.MyTotal != old.MyTotal || g.LastAchievement != old.LastAchievement {
				t.Fatalf("Unexpected outcome: %+v %v", g, err)
			}
			if tt.warning && !g.StoreMissing {
				t.Fatal("Expected pending confirmation")
			}
			if tt.want == unreleased && g.Name != "Atlantis" || tt.want == appUnavailable && g.Name != "App 260" {
				t.Fatal(g.Name)
			}
			if tt.want != "" {
				var counts SyncCounts
				counts.record("260", g, false)
				if counts.Successful() != 1 || counts.NoAchievements != 1 || counts.Unreleased+counts.Unavailable != 1 || g.HasTotal() {
					t.Fatal(counts, g)
				}
			}
		})
	}
}

func TestAvailabilityClearsOnLiveProgress(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/IPlayerService/GetGameAchievements/v1/":
			fmt.Fprint(w, `{"response":{"schema_hash":1,"achievements":[{"internal_name":"a","internal_key":1}]}}`)
		case "/IPlayerService/GetUserAchievements/v1/":
			fmt.Fprint(w, `{"response":{"schema_hash":1,"achievements":[]}}`)
		default:
			t.Error("Unexpected request", r.URL.Path)
		}
	}))
	defer server.Close()
	s := &SteamClient{base: server.URL, storeBase: server.URL, client: server.Client()}
	g, err := s.achievementStats(context.Background(), Config{}, "101", Game{Name: "Custom", NameOverride: true, Availability: appUnavailable, StoreMissing: true}, nil)
	if err != nil || g.GameTotal != 1 || !g.Known || g.Availability != "" || g.StoreMissing || g.Name != "Custom" {
		t.Fatal(g, err)
	}
}

func TestStoreAvailabilityWithMultipleFallbackErrors(t *testing.T) {
	const upcoming = `{"success":true,"data":{"name":"Example","steam_appid":101,"release_date":{"coming_soon":true}}}`
	const missing = `{"success":false}`
	history := Game{Discovery: "play history"}
	confirmed := Game{Discovery: "play history", StoreMissing: true}
	tests := []struct {
		name, store     string
		old             Game
		change          string
		want            string
		pending, failed bool
	}{
		{"Upcoming", upcoming, Game{}, "", unreleased, false, false},
		{"FirstCheck", missing, history, "", "", true, false},
		{"SecondCheck", missing, confirmed, "", appUnavailable, false, false},
		{"UnconfirmedStoreResponse", "{}", history, "", "", false, true},
		{"ManualGame", missing, Game{Discovery: "manual"}, "", "", false, true},
		{"DeniedSchema", upcoming, Game{}, "schema", "", false, true},
		{"DeniedGlobal", upcoming, Game{}, "global", "", false, true},
		{"DeniedPlayer", missing, confirmed, "player", "", false, true},
		{"DeniedPrimary", upcoming, Game{}, "primary", "", false, true},
		{"KnownAchievements", upcoming, Game{Known: true, GameTotal: 10, MyTotal: 2}, "", "", false, true},
		{"BatchAchievements", upcoming, Game{}, "batch", "", false, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/IPlayerService/GetGameAchievements/v1/":
					if tt.change == "primary" {
						w.WriteHeader(http.StatusForbidden)
					}
					fmt.Fprint(w, `{"response":{}}`)
				case "/ISteamUserStats/GetSchemaForGame/v2/":
					w.WriteHeader(http.StatusForbidden)
					if tt.change == "schema" {
						fmt.Fprint(w, `{"error":"Access denied"}`)
						return
					}
					fmt.Fprint(w, `{"game": {}}`)
				case "/ISteamUserStats/GetGlobalAchievementPercentagesForApp/v2/":
					w.WriteHeader(http.StatusForbidden)
					if tt.change == "global" {
						fmt.Fprint(w, "Access denied")
						return
					}
					fmt.Fprint(w, `{}`)
				case "/ISteamUserStats/GetPlayerAchievements/v1/":
					w.WriteHeader(http.StatusForbidden)
					if tt.change == "player" {
						fmt.Fprint(w, `{"playerstats":{"error":"Invalid key","success":false}}`)
						return
					}
					fmt.Fprint(w, `{"playerstats":{"error":"Profile is not public","success":false}}`)
				case "/api/appdetails":
					fmt.Fprintf(w, `{"101":%s}`, tt.store)
				default:
					t.Error("Unexpected request", r.URL.Path)
				}
			}))
			defer server.Close()
			s := &SteamClient{base: server.URL, storeBase: server.URL, client: server.Client()}
			var hint *AchievementProgress
			if tt.change == "batch" {
				hint = &AchievementProgress{Total: 10}
			}
			g, err := s.achievementStats(context.Background(), Config{}, "101", tt.old, hint)
			if (err != nil) != tt.failed || g.Availability != tt.want || (g.Warning != "") != tt.pending || g.GameTotal != tt.old.GameTotal || g.MyTotal != tt.old.MyTotal {
				t.Fatalf("Unexpected outcome: %+v, %v", g, err)
			}
			if tt.pending && !g.StoreMissing || tt.want != "" && g.HasTotal() {
				t.Fatal("Expected an unconfirmed achievement total and matching Store evidence", g)
			}
		})
	}
}

func TestEmptySchemaWithCommunityStats(t *testing.T) {
	const game = `"type":"game","name":"Example","steam_appid":101,"release_date":{"coming_soon":false}`
	const listing = `{"success":true,"data":{` + game + `,"categories":[{"id":2},{"id":29}]}}`
	normal := Game{Name: "Example", Known: true, HasStats: true, Playtime: 1, Error: "Previous error"}
	tests := []struct {
		name, player, store, change string
		old                         Game
		wantZero                    bool
	}{
		{"NoStats", "none", "", "", normal, true},
		{"NewGame", "none", "", "", Game{Name: "Example", HasStats: true, Playtime: 1}, true},
		{"PrivateWithStoreEvidence", "private", listing, "", normal, true},
		{"PrivateWithoutStoreEvidence", "private", "", "", normal, false},
		{"PrivateWithMissingCategories", "private", `{"success":true,"data":{` + game + `}}`, "", normal, false},
		{"AchievementCategory", "private", `{"success":true,"data":{` + game + `,"categories":[{"id":22}]}}`, "", normal, false},
		{"StoreHasAchievements", "private", `{"success":true,"data":{` + game + `,"categories":[{"id":2}],"achievements":{"total":3}}}`, "", normal, false},
		{"NoReleaseState", "private", `{"success":true,"data":{"type":"game","name":"Example","steam_appid":101,"categories":[{"id":2}]}}`, "", normal, false},
		{"WrongApp", "private", strings.Replace(listing, "101", "102", 1), "", normal, false},
		{"TrackedPrivateGame", "private", listing, "", Game{HasStats: true, Tracked: true}, false},
		{"PrivateWithNoSchema", "private", listing, "missing", normal, false},
		{"DeniedProfile", "invalid", listing, "", normal, false},
		{"DeniedGlobal", "none", listing, "global", normal, false},
		{"DeniedPrimary", "none", listing, "primary", normal, false},
		{"PositiveBatch", "none", listing, "batch", normal, false},
		{"PositivePrivateBatch", "private", listing, "batch", normal, false},
		{"PositiveSchema", "none", listing, "definitions", normal, false},
		{"SavedUnlocks", "none", listing, "", Game{HasStats: true, Known: true, GameTotal: 2, MyTotal: 1}, false},
		{"SavedDate", "none", listing, "", Game{HasStats: true, LastAchievement: "2026-01-01T00:00:00Z"}, false},
		{"SavedSets", "private", listing, "", Game{HasStats: true, Sets: []AchievementSet{{Total: 3}}}, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/ISteamUser/GetPlayerSummaries/v2/":
					fmt.Fprint(w, `{"response":{"players":[{"steamid":"76561198000000000","personaname":"Example"}]}}`)
				case "/IPlayerService/GetOwnedGames/v1/":
					fmt.Fprint(w, `{"response":{"game_count":1,"games":[{"appid":101,"name":"Example","has_community_visible_stats":true,"playtime_forever":1}]}}`)
				case "/IPlayerService/GetAchievementsProgress/v1/":
					fmt.Fprint(w, `{"response":{"achievement_progress":[]}}`)
				case "/IPlayerService/GetGameAchievements/v1/":
					if tt.change == "primary" {
						w.WriteHeader(http.StatusForbidden)
					}
					fmt.Fprint(w, `{"response":{}}`)
				case "/ISteamUserStats/GetSchemaForGame/v2/":
					switch tt.change {
					case "missing":
						fmt.Fprint(w, `{}`)
					case "definitions":
						fmt.Fprint(w, `{"game":{"availableGameStats":{"achievements":[{"name":"a"}]}}}`)
					default:
						fmt.Fprint(w, `{"game":{"gameName":"Example"}}`)
					}
				case "/ISteamUserStats/GetGlobalAchievementPercentagesForApp/v2/":
					w.WriteHeader(http.StatusForbidden)
					if tt.change == "global" {
						fmt.Fprint(w, "Access denied")
						return
					}
					fmt.Fprint(w, `{}`)
				case "/ISteamUserStats/GetPlayerAchievements/v1/":
					switch tt.player {
					case "none":
						w.WriteHeader(http.StatusBadRequest)
						fmt.Fprint(w, `{"playerstats":{"error":"Requested app has no stats","success":false}}`)
					case "private":
						w.WriteHeader(http.StatusForbidden)
						fmt.Fprint(w, `{"playerstats":{"error":"Profile is not public","success":false}}`)
					default:
						w.WriteHeader(http.StatusForbidden)
						fmt.Fprint(w, `{"playerstats":{"error":"Invalid key","success":false}}`)
					}
				case "/api/appdetails":
					if tt.store == "" {
						w.WriteHeader(http.StatusForbidden)
						return
					}
					fmt.Fprintf(w, `{"101":%s}`, tt.store)
				default:
					t.Error("Unexpected request", r.URL.Path)
				}
			}))
			defer server.Close()
			s := &SteamClient{base: server.URL, storeBase: server.URL, client: server.Client()}
			var hint *AchievementProgress
			if tt.change == "batch" {
				hint = &AchievementProgress{Total: 10}
			}
			g, err := s.achievementStats(context.Background(), Config{}, "101", tt.old, hint)
			if tt.wantZero {
				if err != nil || !g.Known || g.GameTotal != 0 || g.MyTotal != 0 || g.Error != "" || g.Warning != "" || g.LastChecked == "" {
					t.Fatalf("Expected verified zero, got %+v, %v", g, err)
				}
				a, err := newApp(context.Background(), t.TempDir(), s)
				if err != nil {
					t.Fatal(err)
				}
				a.db.Games["101"] = tt.old
				report := a.diagnose(context.Background(), Config{SteamID: "76561198000000000", APIKey: testAPIKey}, "101")
				if report.Title != "No achievements" || a.db.Games["101"].Error != tt.old.Error {
					t.Fatalf("Expected read-only diagnostics to confirm zero, got %+v", report)
				}
			} else if err == nil || g.GameTotal < tt.old.GameTotal || g.MyTotal != tt.old.MyTotal || g.LastAchievement != tt.old.LastAchievement || len(g.Sets) != len(tt.old.Sets) {
				t.Fatalf("Expected an error with preserved history, got %+v, %v", g, err)
			}
		})
	}
}

func achievementFixtures() map[string]string {
	return map[string]string{
		"GetGameAchievements":                   `{"response":{"schema_hash":2,"achievements":[{"internal_name":"a","internal_key":1},{"internal_name":"b","internal_key":2},{"internal_name":"c","internal_key":3}]}}`,
		"GetSchemaForGame":                      `{"game":{"availableGameStats":{"achievements":[{"name":"a"},{"name":"b"}]}}}`,
		"GetGlobalAchievementPercentagesForApp": `{"achievementpercentages":{"achievements":[{"name":"a"},{"name":"b"}]}}`,
		"GetPlayerAchievements":                 `{"playerstats":{"success":true,"achievements":[{"apiname":"a","achieved":1},{"apiname":"b","achieved":1}]}}`}
}

func TestConflictingAchievementTotals(t *testing.T) {
	f := achievementFixtures()
	client := fixtureSteamClient(f)
	ctx := context.Background()
	hint := &AchievementProgress{Unlocked: 2, Total: 3}
	for _, tracked := range []bool{false, true} {
		old := Game{Name: "Example", Tracked: tracked, EverCompleted: tracked}
		if tracked {
			old.Known, old.GameTotal, old.MyTotal = true, 2, 2
		}
		g, err := client.achievementStats(ctx, Config{}, "101", old, hint)
		if err != nil || !g.Known || g.GameTotal != 3 || g.MyTotal != 2 || g.Complete() ||
			g.Tracked != tracked || g.EverCompleted != tracked || g.Warning == "" {
			t.Fatal("Stale fallback established a completion", g, err)
		}
	}
	old := Game{Name: "Example", Known: true, GameTotal: 3, MyTotal: 2}
	delete(f, "GetGameAchievements")
	g, err := client.achievementStats(ctx, Config{}, "101", old, hint)
	if err != nil || g.Known || g.GameTotal != 3 || g.MyTotal != 2 || g.Warning == "" || g.Tracked {
		t.Fatal("Conflicting hint did not preserve prior values", g, err)
	}
	hint.Total = 2
	g, err = client.achievementStats(ctx, Config{}, "101", old, hint)
	if err != nil || !g.Complete() || g.GameTotal != 2 || !g.Tracked {
		t.Fatal("Confirmed reduction was rejected", g, err)
	}
}

func TestUnlockHistoryAcrossProviders(t *testing.T) {
	f := achievementFixtures()
	client := fixtureSteamClient(f)
	ctx := context.Background()
	old := Game{Name: "Example", Known: true, MyTotal: 2, GameTotal: 3, LastAchievement: "2026-01-01T00:00:00Z"}
	delete(f, "GetPlayerAchievements")
	f["GetUserAchievements"] = `{"response":{"schema_hash":2,"achievements":[{"internal_key":1},{"internal_key":2},{"internal_key":3}]}}`
	g, err := client.achievementStats(ctx, Config{}, "101", old, nil)
	if err == nil || g.MyTotal != 2 || g.LastAchievement != old.LastAchievement {
		t.Fatal("Unconfirmed zero erased progress", g, err)
	}
	g, err = client.achievementStats(ctx, Config{}, "101", old, &AchievementProgress{Total: 3})
	if err != nil || !g.Known || g.MyTotal != 0 || g.LastAchievement != "" {
		t.Fatal("Confirmed reset rejected", g, err)
	}
	f["GetUserAchievements"] = `{"response":{"schema_hash":2,"achievements":[{"internal_key":1,"unlocked":true},{"internal_key":2,"unlocked":true}]}}`
	g, err = client.achievementStats(ctx, Config{}, "101", old, nil)
	if err != nil || g.LastAchievement != old.LastAchievement {
		t.Fatal("Missing modern timestamps erased the date", g, err)
	}
	f = achievementFixtures()
	delete(f, "GetGameAchievements")
	g, err = fixtureSteamClient(f).achievementStats(ctx, Config{}, "101", old, nil)
	if err != nil || g.LastAchievement != old.LastAchievement {
		t.Fatal("Missing fallback timestamps erased the date", g, err)
	}
	if lastUnlockDate(old.LastAchievement, 2, 3, 0) != "" {
		t.Fatal("New unlock inherited an unverified date")
	}
}
