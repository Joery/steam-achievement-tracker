package main

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestReadOnlyDiagnostics(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/ISteamUser/GetPlayerSummaries/v2/":
			fmt.Fprint(w, `{"response":{"players":[{"steamid":"76561198000000000","personaname":"Example"}]}}`)
		case "/IPlayerService/GetOwnedGames/v1/":
			fmt.Fprint(w, `{"response":{"game_count":0,"games":[]}}`)
		default:
			w.WriteHeader(http.StatusForbidden)
		}
	}))
	defer server.Close()
	a, err := newApp(context.Background(), t.TempDir(), &SteamClient{base: server.URL, client: server.Client()})
	if err != nil {
		t.Fatal(err)
	}
	a.config = &Config{SteamID: "76561198000000000", SteamName: "Example", TimeZone: "UTC", APIKey: strings.Repeat("a", 32)}
	a.sessions["test"] = Session{CSRF: "csrf", Expires: time.Now().Add(time.Hour)}
	a.db.Games["123"] = Game{Name: "Existing", Discovery: "library", Known: true, Tracked: true, MyTotal: 2, GameTotal: 2}
	before := a.db.Games["123"]
	req := httptest.NewRequest("POST", "/diagnostics", strings.NewReader("csrf=csrf&id=123"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.AddCookie(&http.Cookie{Name: "sat_session", Value: "test"})
	w := httptest.NewRecorder()
	a.router().ServeHTTP(w, req)
	if w.Code != 200 || !strings.Contains(w.Body.String(), "Diagnostics") || !strings.Contains(w.Body.String(), "Fallback") || !strings.Contains(w.Body.String(), `<summary class="disclosure">Technical details</summary>`) || !strings.Contains(w.Body.String(), `data-tone="error"`) || strings.Contains(w.Body.String(), a.config.APIKey) || !reflect.DeepEqual(before, a.db.Games["123"]) || len(a.db.Games) != 1 {
		t.Fatalf("Diagnostics: %d %s", w.Code, w.Body.String())
	}
	if !strings.Contains(w.Body.String(), ">Existing</dd>") || !strings.Contains(w.Body.String(), ">Not listed</dd>") {
		t.Fatal("Expected the saved title and current library membership")
	}
	if !strings.Contains(w.Body.String(), ">Library</dd>") {
		t.Fatal("Expected a capitalised discovery source in technical details")
	}
}

func TestDiagnosticsDoNotUseStaleCountsOrUnneededFallback(t *testing.T) {
	var fail atomic.Bool
	var fallbackCalls, metadataCalls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/ISteamUser/GetPlayerSummaries/v2/":
			fmt.Fprint(w, `{"response":{"players":[{"steamid":"76561198000000000","personaname":"Test"}]}}`)
		case "/IPlayerService/GetOwnedGames/v1/":
			fmt.Fprint(w, `{"response":{"game_count":1,"games":[{"appid":101,"name":"Example"}]}}`)
		case "/IPlayerService/GetAchievementsProgress/v1/":
			w.WriteHeader(403)
		case "/IPlayerService/GetGameAchievements/v1/":
			fmt.Fprint(w, `{"response":{"schema_hash":20,"achievements":[{"internal_name":"a","internal_key":1},{"internal_name":"b","internal_key":2}]}}`)
		case "/IPlayerService/GetUserAchievements/v1/":
			if fail.Load() {
				w.WriteHeader(403)
				return
			}
			fmt.Fprint(w, `{"response":{"schema_hash":20,"achievements":[{"internal_key":1,"unlocked":true,"unlock_time":1767225600}]}}`)
		case "/ISteamUserStats/GetSchemaForGame/v2/":
			fmt.Fprint(w, `{"game":{"availableGameStats":{"achievements":[{"name":"a"},{"name":"b"}]}}}`)
		case "/ISteamUserStats/GetGlobalAchievementPercentagesForApp/v2/":
			fmt.Fprint(w, `{"achievementpercentages":{"achievements":[{"name":"a"},{"name":"b"}]}}`)
		case "/ISteamUserStats/GetPlayerAchievements/v1/":
			fallbackCalls.Add(1)
			w.WriteHeader(403)
		case "/IStoreBrowseService/GetItems/v1/":
			metadataCalls.Add(1)
			w.WriteHeader(404)
		default:
			w.WriteHeader(404)
		}
	}))
	defer server.Close()
	a, err := newApp(context.Background(), t.TempDir(), &SteamClient{base: server.URL, client: server.Client()})
	if err != nil {
		t.Fatal(err)
	}
	a.db.Games["101"] = Game{Name: "Example", Known: true, MyTotal: 1, GameTotal: 2}
	c := Config{SteamID: "76561198000000000", APIKey: strings.Repeat("a", 32)}
	report := a.diagnose(context.Background(), c, "101")
	if metadataCalls.Load() != 0 {
		t.Fatal("Read-only diagnostics requested icon metadata")
	}
	if report.Tone != "success" || report.Title != "Connected to Steam" {
		t.Fatal(report)
	}
	expectedDetails := []struct {
		name, want string
	}{
		{"Test game", "Example"},
		{"Test App ID", "101"},
		{"In Steam library", "Yes"},
	}
	for _, item := range expectedDetails {
		found := false
		for _, d := range report.Details {
			if d.Name == item.name && d.Result == item.want {
				found = true
			}
		}
		if !found {
			t.Errorf("Expected %s to be %s", item.name, item.want)
		}
	}
	if fallbackCalls.Load() != 0 {
		t.Fatal("Fallback called after primary success")
	}
	for _, d := range report.Details {
		if d.Name == "Fallback" && !d.Optional {
			t.Fatal("Fallback failure incorrectly presented as required")
		}
	}
	fail.Store(true)
	report = a.diagnose(context.Background(), c, "101")
	if report.Tone != "error" || report.Title != "Steam access denied" {
		t.Fatal(report)
	}
	if metadataCalls.Load() != 0 {
		t.Fatal("Read-only diagnostics requested icon metadata")
	}
	for _, d := range report.Details {
		if d.Name == "Personal progress" && !d.OK {
			return
		}
	}
	t.Fatal("Diagnostics did not report unavailable live data")
}

func TestDiagnosticSummary(t *testing.T) {
	tests := []struct {
		name, id, title, tone string
		account, library      bool
	}{
		{"MissingAccount", "101", "Could not connect to Steam", "error", false, false},
		{"PrivateLibrary", "101", "Library unavailable", "error", true, false},
		{"NoGame", "", "Library accessible", "warning", true, true},
		{"Fallback", "101", "Connected using fallback", "warning", true, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/ISteamUser/GetPlayerSummaries/v2/":
					if tt.account {
						fmt.Fprint(w, `{"response":{"players":[{"steamid":"76561198000000000","personaname":"Example"}]}}`)
						return
					}
				case "/IPlayerService/GetOwnedGames/v1/":
					if tt.library {
						fmt.Fprint(w, `{"response":{"game_count":0,"games":[]}}`)
						return
					}
				case "/ISteamUserStats/GetSchemaForGame/v2/":
					fmt.Fprint(w, `{"game":{"availableGameStats":{"achievements":[{"name":"a"}]}}}`)
					return
				case "/ISteamUserStats/GetGlobalAchievementPercentagesForApp/v2/":
					fmt.Fprint(w, `{"achievementpercentages":{"achievements":[{"name":"a"}]}}`)
					return
				case "/ISteamUserStats/GetPlayerAchievements/v1/":
					fmt.Fprint(w, `{"playerstats":{"success":true,"achievements":[{"apiname":"a","achieved":1,"unlocktime":1767225600}]}}`)
					return
				}
				http.Error(w, "Unavailable "+testAPIKey, http.StatusForbidden)
			}))
			defer server.Close()
			a, err := newApp(context.Background(), t.TempDir(), &SteamClient{base: server.URL, client: server.Client()})
			if err != nil {
				t.Fatal(err)
			}
			c := Config{APIKey: testAPIKey, SteamID: "76561198000000000"}
			report := a.diagnose(context.Background(), c, tt.id)
			if report.Title != tt.title || report.Tone != tt.tone || strings.Contains(fmt.Sprint(report), testAPIKey) {
				t.Fatalf("Unexpected diagnostic summary for %s", tt.name)
			}
		})
	}
}

func TestDiagnosticDiscoverySource(t *testing.T) {
	tests := []struct {
		name, source, want string
		exists             bool
	}{
		{"Library", "library", "Library", true},
		{"Manual", "manual", "Manual", true},
		{"PlayHistory", "play history", "Play history", true},
		{"RecentPlayHistory", "recent play history", "Recent play history", true},
		{"CSVImport", "CSV import", "CSV import", true},
		{"ExistingRecord", "", "Existing local record (source unknown)", true},
		{"DirectAppID", "", "Direct App ID", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := diagnosticDiscoverySource(tt.source, tt.exists); got != tt.want {
				t.Errorf("Discovery source = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestDiagnosticErrorDetails(t *testing.T) {
	tests := []struct {
		err   error
		label string
	}{
		{fmt.Errorf("GetGameAchievements: %w", errNoResponse), "Response unavailable"},
		{&steamError{Code: 403, Path: "/ISteamUserStats/GetPlayerAchievements/v1/", Detail: `{"playerstats":{"error":"Profile is not public","success":false}}`}, "Profile is not public"},
		{&steamError{Code: 429, Detail: "Key " + testAPIKey}, "Rate limit reached"},
		{&steamError{Code: 500, Detail: "<b>Failure</b> 76561198000000000"}, "Steam service unavailable"},
	}
	for _, tt := range tests {
		row := diagnosticFailure("Provider", tt.err, testAPIKey)
		if row.Result != tt.label || row.Detail == "" || strings.Contains(row.Detail, testAPIKey) || strings.Contains(row.Detail, "76561198000000000") || strings.Contains(row.Detail, "<b>") {
			t.Fatalf("Unexpected diagnostic for %q", tt.label)
		}
	}
}

func TestDiagnosticAchievementAvailability(t *testing.T) {
	tests := []struct {
		name, schema, store, title, tone string
		game                             Game
	}{
		{"NoAchievements", `{"game":{"gameName":"Game","availableGameStats":{"achievements":[]}}}`, "", "No achievements", "success", Game{Tracked: true}},
		{"EmptyStoreRecord", `{}`, `{"success":false}`, "Achievements unavailable", "warning", Game{}},
		{"Historical", `{}`, `{"success":false}`, "Application unavailable", "info", Game{Discovery: "play history", StoreMissing: true}},
		{"Unreleased", `{}`, `{"success":true,"data":{"name":"Game","release_date":{"coming_soon":true}}}`, "Game not released yet", "info", Game{}},
		{"SavedCounts", `{"game":{"availableGameStats":{"achievements":[]}}}`, "", "Achievements unavailable", "warning", Game{Known: true, Tracked: true, GameTotal: 1, MyTotal: 1}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/ISteamUser/GetPlayerSummaries/v2/":
					fmt.Fprint(w, `{"response":{"players":[{"steamid":"76561198000000000","personaname":"Example"}]}}`)
				case "/IPlayerService/GetOwnedGames/v1/":
					fmt.Fprint(w, `{"response":{"game_count":1,"games":[{"appid":101,"name":"Game","has_community_visible_stats":true}]}}`)
				case "/IPlayerService/GetGameAchievements/v1/":
					fmt.Fprint(w, `{"response":{}}`)
				case "/ISteamUserStats/GetSchemaForGame/v2/":
					fmt.Fprint(w, tt.schema)
				case "/api/appdetails":
					if tt.store == "" {
						w.WriteHeader(404)
						return
					}
					fmt.Fprintf(w, `{"101":%s}`, tt.store)
				default:
					w.WriteHeader(404)
				}
			}))
			defer server.Close()
			a, err := newApp(context.Background(), t.TempDir(), &SteamClient{base: server.URL, storeBase: server.URL, client: server.Client()})
			if err != nil {
				t.Fatal(err)
			}
			a.db.Games["101"] = tt.game
			report := a.diagnose(context.Background(), Config{SteamID: "76561198000000000", APIKey: testAPIKey}, "")
			if report.Title != tt.title || report.Tone != tt.tone || strings.TrimSpace(report.Message) == "" {
				t.Fatalf("Expected %q (%s) with an explanation, got %+v", tt.title, tt.tone, report)
			}
			if !reflect.DeepEqual(a.db.Games["101"], tt.game) {
				t.Fatal("Diagnostics changed the stored game")
			}
		})
	}
}

func TestIndependentDiagnosticLimit(t *testing.T) {
	a, h, cookie := newRouteTestApp(t)
	a.config.APIKey = ""
	post := func(path string) int {
		t.Helper()
		w := httptest.NewRecorder()
		h.ServeHTTP(w, testFormRequest(path, url.Values{"csrf": {"csrf"}, "id": {"101"}}, cookie))
		return w.Code
	}
	for i := 0; i < 8; i++ {
		if status := post("/diagnostics"); status != http.StatusOK {
			t.Fatal("Diagnostics blocked early", status)
		}
	}
	if status := post("/diagnostics"); status != http.StatusTooManyRequests {
		t.Fatal("Diagnostic limit missing", status)
	}
	if status := post("/settings"); status != http.StatusBadRequest || a.loginLimit.attempts != 1 {
		t.Fatal("Settings did not reach password verification", status)
	}
}
