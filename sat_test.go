package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/xml"
	"fmt"
	"html"
	"image"
	"image/jpeg"
	"io"
	"io/fs"
	"mime"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestPersistence(t *testing.T) {
	p := filepath.Join(t.TempDir(), "games.json")
	d := Database{Version: databaseSchema, Games: map[string]Game{"123": {Name: "Original"}}}
	if e := writeJSON(p, d, true); e != nil {
		t.Fatal(e)
	}
	d.Games["123"] = Game{Name: "Updated"}
	if e := writeJSON(p, d, true); e != nil {
		t.Fatal(e)
	}
	var old Database
	if e := readJSON(p+".bak", &old); e != nil || old.Games["123"].Name != "Original" {
		t.Fatal(old, e)
	}
}

func TestPasswordVector(t *testing.T) {
	got := hex.EncodeToString(passwordDigest("password", []byte("salt"), 1))
	if got != "120fb6cffcf8b32c43e7225256c4f837a86548c92ccc35480805987cb70be17b" {
		t.Fatal(got)
	}
}

func testCookie(t *testing.T, w *httptest.ResponseRecorder, name string) *http.Cookie {
	t.Helper()
	for _, c := range w.Result().Cookies() {
		if c.Name == name {
			return c
		}
	}
	t.Fatalf("Missing cookie %s", name)
	return nil
}

func testFormRequest(path string, values url.Values, cookies ...*http.Cookie) *http.Request {
	req := httptest.NewRequest("POST", path, strings.NewReader(values.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	for _, c := range cookies {
		req.AddCookie(c)
	}
	return req
}

func setupTestApp(t *testing.T) (*App, http.Handler, *http.Cookie) {
	t.Helper()
	dir := t.TempDir()
	ctx, cancel := context.WithCancel(context.Background())
	steam := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/ISteamUser/GetPlayerSummaries/v2/":
			fmt.Fprint(w, `{"response":{"players":[{"steamid":"76561198000000000","personaname":"Test Account"}]}}`)
		case "/IPlayerService/GetOwnedGames/v1/":
			fmt.Fprint(w, `{"response":{"game_count":0,"games":[]}}`)
		default:
			w.WriteHeader(404)
		}
	}))
	t.Cleanup(steam.Close)
	t.Cleanup(cancel)
	a, e := newApp(ctx, dir, &SteamClient{base: steam.URL, client: steam.Client()})
	if e != nil {
		t.Fatal(e)
	}
	h := a.router()
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("GET", "/", nil))
	if w.Code != 303 || w.Header().Get("Location") != "/setup" {
		t.Fatal(w.Code)
	}
	w = httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("GET", "/setup", nil))
	if w.Code != 200 || !strings.Contains(w.Body.String(), "Validate and initialize SAT") {
		t.Fatal(w.Code, w.Body.String())
	}
	fc := testCookie(t, w, "sat_form")
	v := url.Values{"csrf": {fc.Value}, "api_key": {strings.Repeat("a", 32)}, "profile": {"76561198000000000"}, "timezone": {"UTC"}, "password": {"test-password-123"}, "confirm": {"test-password-123"}}
	req := testFormRequest("/setup", v, fc)
	w = httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != 303 {
		t.Fatal(w.Code, w.Body.String())
	}
	sc := testCookie(t, w, "sat_session")
	waitForTestSync(t, a)
	return a, h, sc
}

func TestSetupAndAuthentication(t *testing.T) {
	a, h, sc := setupTestApp(t)
	if persisted, legacy, err := loadConfig(a.dir); err != nil || legacy || persisted.Version != configSchema || persisted.APIKey != strings.Repeat("a", 32) {
		t.Fatal("Setup did not persist encrypted credentials", err)
	}
	configBytes, err := os.ReadFile(filepath.Join(a.dir, "config.json"))
	if err != nil || bytes.Contains(configBytes, []byte(`"steam_api_key"`)) || bytes.Contains(configBytes, []byte(strings.Repeat("a", 32))) {
		t.Fatal("Setup persisted plaintext credentials", err)
	}
	req := httptest.NewRequest("GET", "/settings", nil)
	req.AddCookie(sc)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != 200 || !strings.Contains(w.Body.String(), "Test Account") || !strings.Contains(w.Body.String(), "GitHub") {
		t.Fatal(w.Code, w.Body.String())
	}
	req = httptest.NewRequest("POST", "/logout", strings.NewReader("csrf=wrong"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.AddCookie(sc)
	w = httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != 403 {
		t.Fatal("Expected CSRF rejection", w.Code)
	}
}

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

func waitForTestSync(t *testing.T, a *App) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		a.mu.Lock()
		running := a.syncState.Running
		lastSync := a.db.LastSync
		a.mu.Unlock()
		if !running {
			if lastSync == "" {
				t.Fatal("Initial sync did not finish")
			}
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("Initial sync did not finish")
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

func TestHTTPSetupAndDashboard(t *testing.T) {
	a, h, sc := setupTestApp(t)
	a.mu.Lock()
	a.db.Games["123"] = Game{Name: "Test Game", Tracked: true, Known: true, MyTotal: 5, GameTotal: 6, EverCompleted: true, LastAchievement: "2026-01-01", LastCompleted: "2025-01-01"}
	a.mu.Unlock()
	req := httptest.NewRequest("GET", "/", nil)
	req.AddCookie(sc)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != 200 || !strings.Contains(w.Body.String(), "Test Game") || !strings.Contains(w.Body.String(), "</html>") {
		t.Fatal(w.Code, w.Body.String())
	}
	req = httptest.NewRequest("POST", "/sync", strings.NewReader("csrf=wrong"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.AddCookie(sc)
	w = httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != 403 {
		t.Fatalf("Expected CSRF rejection, got %d", w.Code)
	}
}

func TestAnnualStats(t *testing.T) {
	db := Database{Games: map[string]Game{"1": {Tracked: true, EverCompleted: true, LastCompleted: "2026-01-01"}, "2": {Tracked: true, Sets: []AchievementSet{{ID: "base", Base: true, LastCompleted: "2025-01-01"}, {ID: "dlc", LastCompleted: "2026-01-01"}, {ID: "dlc", LastCompleted: "2026-01-01"}}}, "3": {Tracked: true, EverCompleted: true}}}
	years, unknown := annualStats(db, time.UTC)
	if len(years) != 2 || years[0] != (YearStat{2026, 1, 1}) || years[1] != (YearStat{2025, 1, 0}) || unknown != 1 {
		t.Fatalf("%+v / %d", years, unknown)
	}
}

func TestCSV(t *testing.T) {
	rows, e := parseCSV(strings.NewReader("\ufeffTitle;ID;My Achievements;Total Achievements;Date\nGame;123;5;6;2026-01-01\n"))
	if e != nil || len(rows) != 1 || rows[0].Total != 6 || !rows[0].Known {
		t.Fatalf("%+v %v", rows, e)
	}
	db := Database{Games: map[string]Game{"123": {Name: "Game", Tracked: true, Known: true, MyTotal: 5, GameTotal: 6, LastAchievement: "2026-01-01"}}}
	var out strings.Builder
	if e = exportCSV(&out, db, time.UTC); e != nil {
		t.Fatal(e)
	}
	rows, e = parseCSV(strings.NewReader(out.String()))
	if e != nil || len(rows) != 1 || rows[0].Date != "2026-01-01" {
		t.Fatal(out.String(), rows, e)
	}
	if _, e = parseCSV(strings.NewReader("Name,ID,My Total,Game Total\nA,123,1,2\nB,123,0,1\n")); e == nil {
		t.Fatal("Accepted duplicate ID")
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

func TestImportUniqueAppIDs(t *testing.T) {
	a, err := newApp(context.Background(), t.TempDir(), newSteamClient())
	if err != nil {
		t.Fatal(err)
	}
	a.config = &Config{TimeZone: "UTC"}
	a.sessions["test"] = Session{CSRF: "csrf", Expires: time.Now().Add(time.Hour)}
	a.db.Games["101"] = Game{Name: "Custom name", Tracked: true, Known: true, MyTotal: 2, GameTotal: 3, LastChecked: "2026-01-01T00:00:00Z", LastAchievement: "2026-01-01"}
	if err := a.saveLocked(); err != nil {
		t.Fatal(err)
	}
	before := a.db.Games["101"]
	post := func(csv string) *httptest.ResponseRecorder {
		var body bytes.Buffer
		mw := multipart.NewWriter(&body)
		if err := mw.WriteField("csrf", "csrf"); err != nil {
			t.Fatal(err)
		}
		f, err := mw.CreateFormFile("csv", "games.csv")
		if err != nil {
			t.Fatal(err)
		}
		if _, err = f.Write([]byte(csv)); err != nil {
			t.Fatal(err)
		}
		if err = mw.Close(); err != nil {
			t.Fatal(err)
		}
		r := httptest.NewRequest("POST", "/import", &body)
		r.Header.Set("Content-Type", mw.FormDataContentType())
		r.AddCookie(&http.Cookie{Name: "sat_session", Value: "test"})
		w := httptest.NewRecorder()
		a.router().ServeHTTP(w, r)
		return w
	}
	header := "Game,App ID,My total,Game total,Last achievement\n"
	w := post(header + "New game,102,0,2,\nOther,102,0,3,\n")
	if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "Duplicate App ID 102") || len(a.db.Games) != 1 || !reflect.DeepEqual(before, a.db.Games["101"]) {
		t.Fatalf("Duplicate import modified data or was accepted: %d %s", w.Code, w.Body.String())
	}
	w = post(header + "New game,0101,0,2,\n")
	if w.Code != http.StatusBadRequest || len(a.db.Games) != 1 {
		t.Fatal("Noncanonical App ID was accepted")
	}
	valid := header + "Imported name,101,0,10,2025-01-01\nSame name,102,0,2,\nSame name,103,0,3,\n"
	for i := 0; i < 2; i++ {
		w = post(valid)
		if w.Code != http.StatusSeeOther || len(a.db.Games) != 3 || !reflect.DeepEqual(before, a.db.Games["101"]) || !a.db.Games["102"].Tracked || !a.db.Games["103"].Tracked {
			t.Fatalf("Merge/reimport %d: %d %s", i, w.Code, w.Body.String())
		}
	}
	var saved Database
	if err := readJSON(a.dir+"/games.json", &saved); err != nil || len(saved.Games) != 3 {
		t.Fatalf("Persisted import: %v, %d games", err, len(saved.Games))
	}
}

func TestCSVFilenameAndHeaders(t *testing.T) {
	tz, err := time.LoadLocation("Europe/Amsterdam")
	if err != nil {
		t.Fatal(err)
	}
	if got := exportFilename(time.Date(2025, 12, 31, 23, 0, 0, 0, time.UTC), tz); got != "sat-games-20260101000000.csv" {
		t.Fatal(got)
	}
	var out strings.Builder
	if err := exportCSV(&out, Database{Games: map[string]Game{}}, tz); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(out.String(), "\ufeffGame,App ID,My total,Game total,Last achievement\r\n") {
		t.Fatal(out.String())
	}
	for _, input := range []string{"Game,App ID,My total,Game total,Last achievement\nA,123,1,1,2026-01-01\nA,123,1,1,2026-01-01\n", "Game,App ID,My total\nA,0123,1\n"} {
		if _, err := parseCSV(strings.NewReader(input)); err == nil {
			t.Fatal("Invalid App ID accepted")
		}
	}
}

func TestHTTPExport(t *testing.T) {
	a, err := newApp(context.Background(), t.TempDir(), newSteamClient())
	if err != nil {
		t.Fatal(err)
	}
	a.config = &Config{TimeZone: "Europe/Amsterdam"}
	a.sessions["test"] = Session{CSRF: "csrf", Expires: time.Now().Add(time.Hour)}
	a.db.Games["101"] = Game{Name: "Tracked game", Tracked: true, Known: true, MyTotal: 1, GameTotal: 2, LastAchievement: "2025-12-31T23:00:00Z"}
	a.db.Games["102"] = Game{Name: "Untracked game"}
	req := httptest.NewRequest("GET", "/export", nil)
	req.AddCookie(&http.Cookie{Name: "sat_session", Value: "test"})
	w := httptest.NewRecorder()
	a.router().ServeHTTP(w, req)
	kind, params, err := mime.ParseMediaType(w.Header().Get("Content-Disposition"))
	if w.Code != http.StatusOK || err != nil || kind != "attachment" || !regexp.MustCompile(`^sat-games-[0-9]{14}\.csv$`).MatchString(params["filename"]) {
		t.Fatalf("Export failed: %d %v", w.Code, w.Header())
	}
	rows, err := parseCSV(w.Body)
	if err != nil || len(rows) != 1 || rows[0].ID != "101" || rows[0].Date != "2026-01-01" {
		t.Fatalf("Export roundtrip: %+v %v", rows, err)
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
	a.db.Games["123"] = Game{Name: "Existing", Known: true, Tracked: true, MyTotal: 2, GameTotal: 2}
	before := a.db.Games["123"]
	req := httptest.NewRequest("POST", "/diagnostics", strings.NewReader("csrf=csrf&id=123"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.AddCookie(&http.Cookie{Name: "sat_session", Value: "test"})
	w := httptest.NewRecorder()
	a.router().ServeHTTP(w, req)
	if w.Code != 200 || !strings.Contains(w.Body.String(), "Diagnostics") || !strings.Contains(w.Body.String(), "Fallback GetPlayerAchievements") || strings.Contains(w.Body.String(), a.config.APIKey) || !reflect.DeepEqual(before, a.db.Games["123"]) || len(a.db.Games) != 1 {
		t.Fatalf("Diagnostics: %d %s", w.Code, w.Body.String())
	}
}

func TestPermissionPauseAndSyncSummary(t *testing.T) {
	playerCalls := atomic.Int32{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/IPlayerService/GetOwnedGames/v1/":
			fmt.Fprint(w, `{"response":{"game_count":5,"games":[{"appid":101,"name":"One","has_community_visible_stats":true},{"appid":102,"name":"Two","has_community_visible_stats":true},{"appid":103,"name":"Three","has_community_visible_stats":true},{"appid":104,"name":"Four","has_community_visible_stats":true},{"appid":105,"name":"Five","has_community_visible_stats":true}]}}`)
		case "/ISteamUserStats/GetSchemaForGame/v2/":
			fmt.Fprint(w, `{"game":{"availableGameStats":{"achievements":[{"name":"a"}]}}}`)
		case "/ISteamUserStats/GetGlobalAchievementPercentagesForApp/v2/":
			fmt.Fprint(w, `{"achievementpercentages":{"achievements":[{"name":"a"}]}}`)
		case "/ISteamUserStats/GetPlayerAchievements/v1/":
			playerCalls.Add(1)
			w.WriteHeader(403)
			fmt.Fprint(w, `<p>Profile is private</p>`)
		default:
			w.WriteHeader(404)
		}
	}))
	defer server.Close()
	a, e := newApp(context.Background(), t.TempDir(), &SteamClient{base: server.URL, client: server.Client()})
	if e != nil {
		t.Fatal(e)
	}
	a.config = &Config{SteamID: "76561198000000000", APIKey: strings.Repeat("a", 32), TimeZone: "UTC"}
	a.syncState = SyncState{Running: true}
	a.runSync(*a.config, "")
	st := a.syncSnapshot()
	if st.Running || !st.Warning || st.Done != 3 || st.Total != 5 || st.PersonalUnavailable != 3 || playerCalls.Load() != 3 || st.LastSync != "" || !strings.Contains(st.Message, "paused") {
		t.Fatalf("%+v / calls %d", st, playerCalls.Load())
	}
	for _, g := range a.db.Games {
		if g.HasUnlocked() || g.Complete() {
			t.Fatalf("Invented personal count: %+v", g)
		}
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

func TestQueueIndividualSync(t *testing.T) {
	a, err := newApp(context.Background(), t.TempDir(), newSteamClient())
	if err != nil {
		t.Fatal(err)
	}
	a.config = &Config{TimeZone: "UTC", APIKey: strings.Repeat("a", 32)}
	a.syncState.Running = true
	if !a.startSync("123") || !a.startSync("123") || a.startSync("") || len(a.pending) != 1 || !a.pending["123"] {
		t.Fatal("Individual queue not deduplicated")
	}
}

func TestSuggestionOrder(t *testing.T) {
	a, err := newApp(context.Background(), t.TempDir(), newSteamClient())
	if err != nil {
		t.Fatal(err)
	}
	a.config = &Config{SteamID: "76561198000000000", TimeZone: "UTC"}
	a.db.Games["101"] = Game{Name: "Z Higher", Known: true, MyTotal: 501, GameTotal: 1000}
	a.db.Games["102"] = Game{Name: "A Lower", Known: true, MyTotal: 500, GameTotal: 1000}
	a.db.Games["103"] = Game{Name: "Untouched", Known: true, GameTotal: 4}
	a.db.Games["104"] = Game{Name: "Unknown Game", TotalKnown: true, GameTotal: 5}
	w := httptest.NewRecorder()
	a.dashboard(w, httptest.NewRequest("GET", "/", nil), Session{})
	body := w.Body.String()
	hi, lo, zero, unknown := strings.Index(body, "Z Higher"), strings.Index(body, "A Lower"), strings.Index(body, "Untouched"), strings.Index(body, "Unknown Game")
	if hi < 0 || lo <= hi || zero <= lo || unknown <= zero || !strings.Contains(body, "Achievement data unavailable") {
		t.Fatal("Incorrect suggestion grouping/order")
	}
}

func TestHiddenRoundtripAndRendering(t *testing.T) {
	dir := t.TempDir()
	a, e := newApp(context.Background(), dir, newSteamClient())
	if e != nil {
		t.Fatal(e)
	}
	a.config = &Config{Version: 1, SteamID: "76561198000000000", SteamName: "Example", APIKey: strings.Repeat("a", 32), TimeZone: "Europe/Amsterdam", PasswordHash: strings.Repeat("a", 64), PasswordSalt: strings.Repeat("b", 64)}
	a.db.LastSync = "2025-12-31T23:00:00Z"
	a.db.Games["101"] = Game{Name: "Hidden Test", IconAttempt: "2026-01-01T00:00:00Z", Tracked: true, Known: true, MyTotal: 10, GameTotal: 10, EverCompleted: true, LastCompleted: "2026-01-01"}
	a.db.Games["102"] = Game{Name: "Visible Test", Tracked: true, Known: true, MyTotal: 2, GameTotal: 2, LastAchievement: "2025-12-31T23:00:00Z", EverCompleted: true, LastCompleted: "2025-12-31T23:00:00Z"}
	a.db.Games["103"] = Game{Name: "Z Higher", Known: true, MyTotal: 501, GameTotal: 1000}
	a.db.Games["104"] = Game{Name: "A Lower", Known: true, MyTotal: 500, GameTotal: 1000}
	a.db.Games["105"] = Game{Name: "Untouched", Known: true, GameTotal: 4}
	a.db.Games["106"] = Game{Name: "Unknown Game", TotalKnown: true, GameTotal: 5}
	a.sessions["test"] = Session{CSRF: "csrf", Expires: time.Now().Add(time.Hour)}
	h := a.router()
	req := httptest.NewRequest("POST", "/hide", strings.NewReader("csrf=csrf&id=101&action=hide"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.AddCookie(&http.Cookie{Name: "sat_session", Value: "test"})
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != 303 || !a.db.Games["101"].Hidden {
		t.Fatal(w.Code, w.Body.String())
	}
	var db Database
	if e = readJSON(filepath.Join(dir, "games.json"), &db); e != nil || !db.Games["101"].Hidden {
		t.Fatal(e, db)
	}
	years, _ := annualStats(db, time.UTC)
	if len(years) != 1 || years[0].Games != 1 {
		t.Fatal(years)
	}
	var csv strings.Builder
	_ = exportCSV(&csv, db, time.UTC)
	if strings.Contains(csv.String(), "Hidden Test") {
		t.Fatal(csv.String())
	}
	req = httptest.NewRequest("GET", "/", nil)
	req.AddCookie(&http.Cookie{Name: "sat_session", Value: "test"})
	w = httptest.NewRecorder()
	h.ServeHTTP(w, req)
	body := w.Body.String()
	if w.Code != 200 || !strings.Contains(body, "</html>") || !strings.Contains(body, "01/01/2026 00:00:00") || !strings.Contains(body, `class="mono date-cell">01/01/2026</td>`) || !strings.Contains(body, `Hidden (<span class="filter-count">1</span>)`) || !strings.Contains(body, `data-hidden="true"`) || !strings.Contains(body, "Achievement data unavailable") || strings.Index(body, "Z Higher") > strings.Index(body, "A Lower") {
		t.Fatalf("Render check failed %d", w.Code)
	}
	_ = os.WriteFile(filepath.Join(dir, "icons", "101.jpg"), testJPEG(t, 32, 32), 0600)
	req = httptest.NewRequest("POST", "/hide", strings.NewReader("csrf=csrf&id=101&action=unhide"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.AddCookie(&http.Cookie{Name: "sat_session", Value: "test"})
	w = httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != 303 || a.db.Games["101"].Hidden {
		t.Fatal(w.Code)
	}
}

func TestV01JSONCompatible(t *testing.T) {
	var db Database
	if e := json.Unmarshal([]byte(`{"schema_version":1,"games":{"123":{"name":"Old","my_total":66,"game_total":66,"counts_known":true,"tracked":true,"ever_completed":true}}}`), &db); e != nil || !db.Games["123"].Complete() || db.Games["123"].Hidden {
		t.Fatal(e, db)
	}
}

func TestTimeZoneAsset(t *testing.T) {
	a, err := newApp(context.Background(), t.TempDir(), newSteamClient())
	if err != nil {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	a.router().ServeHTTP(w, httptest.NewRequest("GET", "/timezones.json", nil))
	var zones []string
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &zones) != nil || len(zones) < 100 || !strings.Contains(w.Body.String(), "Europe/Amsterdam") {
		t.Fatal("Timezone asset unavailable")
	}
	w = httptest.NewRecorder()
	a.router().ServeHTTP(w, httptest.NewRequest("GET", "/setup", nil))
	if w.Code != 200 || !strings.Contains(w.Body.String(), `data-detect-zone="true"`) || !strings.Contains(w.Body.String(), `id="copy-domain"`) {
		t.Fatal("Setup timezone or domain fields unavailable")
	}
}

func TestLocalizedDates(t *testing.T) {
	tz, err := time.LoadLocation("Europe/Amsterdam")
	if err != nil {
		t.Fatal(err)
	}
	if displayDate("2025-12-31T23:00:00Z", tz) != "01/01/2026" || displayTime("2025-12-31T23:00:00Z", tz) != "01/01/2026 00:00:00" || formatDate("2025-12-31T23:00:00Z", tz) != "2026-01-01" || displayDate("2026-01-01", tz) != "01/01/2026" {
		t.Fatal("Incorrect localized date")
	}
}

func TestReleaseVersionComparison(t *testing.T) {
	tests := []struct {
		candidate, current string
		want               bool
	}{
		{"v0.2.0", "0.1.0", true},
		{"v0.2.0", "0.2.0", false},
		{"v0.3.0", "0.3.1", false},
		{"1.0.0", "1.0.0-beta.1", true},
		{"1.0.0-beta.1", "1.0.0", false},
		{"1.1.0-beta.1", "1.0.0", true},
		{"1.0.0-"+strings.Repeat("x", 123), "0.0.0", false},
	}
	for _, tt := range tests {
		t.Run(tt.candidate+"_vs_"+tt.current, func(t *testing.T) {
			if got := newerVersion(tt.candidate, tt.current); got != tt.want {
				t.Fatalf("newerVersion(%q, %q) = %t, want %t", tt.candidate, tt.current, got, tt.want)
			}
		})
	}
}

func TestUpdateChannel(t *testing.T) {
	tests := []struct {
		current, built, configured, want string
	}{
		{"0.2.0", "", "", "latest"},
		{"0.2.0", "latest", "", "latest"},
		{"0.2.0", "beta", "", "beta"},
		{"1.0.0-beta.1", "", "", "beta"},
		{"1.0.0-beta.1", "beta", "", "beta"},
	}
	for _, tt := range tests {
		if got := resolveUpdateChannel(tt.current, tt.built, tt.configured); got != tt.want {
			t.Errorf("resolveUpdateChannel(%q, %q, %q) = %q, want %q", tt.current, tt.built, tt.configured, got, tt.want)
		}
	}
}

func TestStableReleaseCheck(t *testing.T) {
	tests := []struct {
		name, current, body, latest string
		status                      int
		available, failed           bool
	}{
		{"newer", "0.2.0", `{"tag_name":"v0.3.0"}`, "0.3.0", 200, true, false},
		{"same", "0.2.0", `{"tag_name":"v0.2.0"}`, "0.2.0", 200, false, false},
		{"older", "1.0.0-beta.1", `{"tag_name":"v0.4.1"}`, "0.4.1", 200, false, false},
		{"stableAfterBeta", "1.0.0-beta.1", `{"tag_name":"v1.0.0"}`, "1.0.0", 200, true, false},
		{"prereleaseFlag", "0.2.0", `{"tag_name":"v1.0.0","prerelease":true}`, "", 200, false, true},
		{"prereleaseSuffix", "0.2.0", `{"tag_name":"v1.0.0-beta.1"}`, "", 200, false, true},
		{"draft", "0.2.0", `{"tag_name":"v1.0.0","draft":true}`, "", 200, false, true},
		{"noStableRelease", "0.2.0", `{}`, "", 404, false, true},
		{"badResponse", "0.2.0", `not JSON`, "", 200, false, true},
		{"rateLimit", "0.2.0", `{}`, "", 429, false, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/releases/latest" || r.URL.RawQuery != "" || r.Header.Get("Authorization") != "" {
					t.Errorf("Unexpected request: %s %s", r.Method, r.URL)
				}
				w.WriteHeader(tt.status)
				fmt.Fprint(w, tt.body)
			}))
			defer server.Close()
			u := checkRelease(context.Background(), server.Client(), server.URL+"/releases", tt.current, "latest")
			if u.Error != tt.failed || u.Available != tt.available || u.Latest != tt.latest || u.Checked == "" {
				t.Fatal(u)
			}
		})
	}
}

func TestBetaReleaseCheck(t *testing.T) {
	tests := []struct {
		name, current, body, latest string
		available, failed           bool
	}{
		{"stableCatchesUp", "0.1.0", `[{"tag_name":"v0.1.0","prerelease":true},{"tag_name":"v0.2.0"}]`, "0.2.0", true, false},
		{"keepFutureBeta", "1.0.0-beta.1", `[{"tag_name":"v0.4.1"},{"tag_name":"v1.0.0-beta.1","prerelease":true}]`, "1.0.0-beta.1", false, false},
		{"stableSupersedesBeta", "1.0.0-beta.1", `[{"tag_name":"v1.0.0"},{"tag_name":"v1.0.0-beta.2","prerelease":true}]`, "1.0.0", true, false},
		{"higherBeta", "1.0.0-beta.2", `[{"tag_name":"v1.0.0-beta.2","prerelease":true},{"tag_name":"v0.4.1"},{"tag_name":"v1.0.0-beta.3","prerelease":true}]`, "1.0.0-beta.3", true, false},
		{"numericPrerelease", "0.2.0", `[{"tag_name":"v0.3.0","prerelease":true}]`, "0.3.0", true, false},
		{"noReleases", "0.2.0", `[]`, "", false, true},
		{"invalidResponse", "0.2.0", `null`, "", false, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/releases" || r.URL.Query().Get("page") != "1" || r.URL.Query().Get("per_page") != "100" || r.Header.Get("Authorization") != "" {
					t.Errorf("Unexpected request: %s %s", r.Method, r.URL)
				}
				fmt.Fprint(w, tt.body)
			}))
			defer server.Close()
			u := checkRelease(context.Background(), server.Client(), server.URL+"/releases", tt.current, "beta")
			if u.Error != tt.failed || u.Available != tt.available || u.Latest != tt.latest || u.Checked == "" {
				t.Fatal(u)
			}
		})
	}
}

func TestBetaReleasePagination(t *testing.T) {
	for _, fail := range []bool{false, true} {
		t.Run(fmt.Sprint("PageError_", fail), func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Query().Get("page") {
				case "1":
					releases := make([]githubRelease, 100)
					for i := range releases {
						releases[i].Tag = "0.4.1"
					}
					_ = json.NewEncoder(w).Encode(releases)
				case "2":
					if fail {
						w.WriteHeader(http.StatusTooManyRequests)
					} else {
						fmt.Fprint(w, `[{"tag_name":"v1.0.0-beta.1","prerelease":true}]`)
					}
				default:
					t.Errorf("unexpected page: %s", r.URL)
					w.WriteHeader(http.StatusBadRequest)
				}
			}))
			defer server.Close()
			u := checkRelease(context.Background(), server.Client(), server.URL+"/releases", "0.2.0", "beta")
			if fail {
				if !u.Error || u.Available || u.Latest != "" {
					t.Fatal(u)
				}
			} else if u.Error || !u.Available || u.Latest != "1.0.0-beta.1" {
				t.Fatal(u)
			}
		})
	}
}

func TestDisabledReleaseCheck(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Error("Disabled or invalid check made a network request")
	}))
	defer server.Close()
	u := checkRelease(context.Background(), server.Client(), server.URL+"/releases", "0.2.0", "disabled")
	if u != (UpdateInfo{}) {
		t.Fatal(u)
	}
	u = checkRelease(context.Background(), server.Client(), server.URL+"/releases", "invalid", "latest")
	if !u.Error || u.Available {
		t.Fatal(u)
	}
}

func TestDataDirectoryPermissions(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "data")
	if err := prepareDataDir(dir); err != nil {
		t.Fatal(err)
	}
	if info, err := os.Stat(filepath.Join(dir, "icons")); err != nil || !info.IsDir() {
		t.Fatal("Icons directory not created", err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 1 {
		t.Fatal("Permission probe left files behind", entries, err)
	}
	if err = os.WriteFile(filepath.Join(dir, "file"), []byte("Not a directory"), 0600); err != nil {
		t.Fatal(err)
	}
	if err = prepareDataDir(filepath.Join(dir, "file")); err == nil || !strings.Contains(err.Error(), "UID") {
		t.Fatal("Missing permission error", err)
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

func TestBatchProgressValidation(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/IPlayerService/GetAchievementsProgress/v1/" {
			t.Error("Unexpected endpoint", r.URL.Path)
		}
		var input struct {
			SteamID string   `json:"steamid"`
			AppIDs  []uint32 `json:"appids"`
		}
		if err := json.Unmarshal([]byte(r.URL.Query().Get("input_json")), &input); err != nil || input.SteamID != "76561198000000000" || len(input.AppIDs) != 4 {
			t.Errorf("Unexpected batch input: %+v, %v", input, err)
		}
		fmt.Fprint(w, `{"response":{"achievement_progress":[{"appid":101,"total":64},{"appid":102,"unlocked":2,"total":10},{"appid":103,"unlocked":5,"total":2},{"appid":999,"total":1}]}}`)
	}))
	defer server.Close()
	s := &SteamClient{base: server.URL, client: server.Client()}
	out, err := s.achievementProgress(context.Background(), Config{SteamID: "76561198000000000"}, []string{"101", "102", "103", "104"})
	if err != nil || len(out) != 2 || out["101"] != (AchievementProgress{0, 64}) || out["102"] != (AchievementProgress{2, 10}) {
		t.Fatalf("Unexpected hints: %+v, %v", out, err)
	}
	if _, ok := out["104"]; ok {
		t.Fatal("Missing result interpreted as zero")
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

func TestRenameAndAssetRoutes(t *testing.T) {
	a, err := newApp(context.Background(), t.TempDir(), newSteamClient())
	if err != nil {
		t.Fatal(err)
	}
	a.config = &Config{SteamID: "76561198000000000", TimeZone: "UTC"}
	a.sessions["test"] = Session{CSRF: "csrf", Expires: time.Now().Add(time.Hour)}
	a.db.Games["5324440"] = Game{Name: "App 5324440", Tracked: true}
	h := a.router()
	for _, path := range []string{"/css/bootstrap.min.css", "/css/style.css", "/css/dashboard.css", "/css/sync.css", "/css/dialogs.css", "/css/forms.css", "/css/responsive.css", "/js/app.js", "/js/forms.js", "/js/dialogs.js", "/js/dashboard.js", "/js/sync.js", "/timezones.json"} {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest("GET", path, nil))
		if w.Code != 200 || w.Body.Len() == 0 || w.Header().Get("Cache-Control") != "no-cache" {
			t.Fatalf("Asset missing: %s (%d)", path, w.Code)
		}
	}
	params := url.Values{"csrf": {"csrf"}, "id": {"5324440"}, "name": {"Meltdown Crew Demo"}}
	req := httptest.NewRequest("POST", "/rename", strings.NewReader(params.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.AddCookie(&http.Cookie{Name: "sat_session", Value: "test"})
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if g := a.db.Games["5324440"]; w.Code != 303 || g.Name != "Meltdown Crew Demo" || !g.NameOverride {
		t.Fatalf("Rename failed: %d %+v", w.Code, g)
	}
	var db Database
	if err := readJSON(filepath.Join(a.dir, "games.json"), &db); err != nil || !db.Games["5324440"].NameOverride {
		t.Fatalf("Custom title not persisted: %+v, %v", db, err)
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
	if fallbackCalls.Load() != 0 {
		t.Fatal("Fallback called after primary success")
	}
	for _, d := range report {
		if d.Name == "Fallback GetPlayerAchievements" && !d.Optional {
			t.Fatal("Fallback failure incorrectly presented as required")
		}
	}
	fail.Store(true)
	report = a.diagnose(context.Background(), c, "101")
	if metadataCalls.Load() != 0 {
		t.Fatal("Read-only diagnostics requested icon metadata")
	}
	for _, d := range report {
		if d.Name == "Personal access" && !d.OK {
			return
		}
	}
	t.Fatal("Diagnostics did not report unavailable live data")
}

func TestInterfaceIcons(t *testing.T) {
	a, err := newApp(context.Background(), t.TempDir(), newSteamClient())
	if err != nil {
		t.Fatal(err)
	}
	h := a.router()
	get := func(path string, authenticated bool) *httptest.ResponseRecorder {
		req := httptest.NewRequest("GET", path, nil)
		if authenticated {
			req.AddCookie(&http.Cookie{Name: "sat_session", Value: "test"})
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		return w
	}
	checkIcons := func(path string, authenticated bool, icons ...string) {
		t.Helper()
		w := get(path, authenticated)
		if w.Code != 200 || !strings.Contains(w.Body.String(), "</html>") {
			t.Fatalf("GET %s: %d", path, w.Code)
		}
		for _, icon := range icons {
			if !strings.Contains(w.Body.String(), "/img/bootstrap-icons.svg#"+icon) {
				t.Errorf("Missing icon %s on %s", icon, path)
			}
		}
	}
	checkIcons("/setup", false, "copy", "github", "steam")
	a.config = &Config{SteamID: "76561198000000000", SteamName: "Example", TimeZone: "UTC"}
	a.sessions["test"] = Session{CSRF: "csrf", Expires: time.Now().Add(time.Hour)}
	a.db.Games["101"] = Game{Name: "Visible game", Tracked: true, Known: true, MyTotal: 2, GameTotal: 2}
	a.db.Games["102"] = Game{Name: "Hidden game", Tracked: true, Hidden: true, Known: true, MyTotal: 2, GameTotal: 2}
	checkIcons("/login", false, "github", "steam")
	checkIcons("/settings", true, "arrow-clockwise", "arrow-left", "gear", "github", "steam")
	checkIcons("/", true, "arrow-clockwise", "bar-chart", "box-arrow-right", "download", "eye", "eye-slash", "gear", "github", "moon-stars", "pencil", "plus-lg", "steam", "sun", "upload", "x-lg")
	w := get("/img/bootstrap-icons.svg", false)
	if w.Code != 200 || !strings.Contains(w.Header().Get("Content-Type"), "image/svg+xml") || w.Header().Get("Cache-Control") != "no-cache" {
		t.Fatalf("Invalid icon response: %d %v", w.Code, w.Header())
	}
	if w := get("/icons/101.jpg", false); w.Code != 303 {
		t.Fatalf("Private game icon was accessible without authentication: %d", w.Code)
	}
	symbols := map[string]bool{}
	decoder := xml.NewDecoder(strings.NewReader(w.Body.String()))
	for {
		token, err := decoder.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		if element, ok := token.(xml.StartElement); ok && element.Name.Local == "symbol" {
			for _, attr := range element.Attr {
				if attr.Name.Local == "id" {
					symbols[attr.Value] = true
				}
			}
		}
	}
	re := regexp.MustCompile(`template "icon" "([a-z-]+)"`)
	files, err := fs.Glob(webFS, "web/*.html")
	if err != nil {
		t.Fatal(err)
	}
	partials, err := fs.Glob(webFS, "web/partials/*.html")
	if err != nil {
		t.Fatal(err)
	}
	for _, file := range append(files, partials...) {
		content, err := webFS.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		for _, match := range re.FindAllStringSubmatch(string(content), -1) {
			if !symbols[match[1]] {
				t.Errorf("Missing SVG icon %s in %s", match[1], file)
			}
		}
	}
}

func TestSyncProgressText(t *testing.T) {
	tests := []struct {
		state SyncState
		want  string
	}{
		{SyncState{}, ""},
		{SyncState{Running: true}, "Preparing…"},
		{SyncState{Running: true, Total: 1000}, "0 / 1000 (0%)"},
		{SyncState{Running: true, Done: 500, Total: 1000}, "500 / 1000 (50%)"},
		{SyncState{Running: true, Done: 1, Total: 3}, "1 / 3 (33%)"},
		{SyncState{Running: true, Done: 1000, Total: 1000}, "1000 / 1000 (100%)"},
		{SyncState{Done: 1000, Total: 1000}, ""},
	}
	for _, tt := range tests {
		if got := tt.state.ProgressText(); got != tt.want {
			t.Errorf("ProgressText(%+v) = %q, want %q", tt.state, got, tt.want)
		}
	}
}

func TestSyncProgressRendering(t *testing.T) {
	a, err := newApp(context.Background(), t.TempDir(), newSteamClient())
	if err != nil {
		t.Fatal(err)
	}
	a.config = &Config{SteamID: "76561198000000000", SteamName: "Example", TimeZone: "UTC"}
	a.sessions["test"] = Session{CSRF: "csrf", Expires: time.Now().Add(time.Hour)}
	a.syncState = SyncState{Running: true, Done: 500, Total: 1000, Message: "Synchronizing"}
	h := a.router()
	get := func(path string) *httptest.ResponseRecorder {
		req := httptest.NewRequest("GET", path, nil)
		req.AddCookie(&http.Cookie{Name: "sat_session", Value: "test"})
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		if w.Code != 200 {
			t.Fatalf("GET %s: %d", path, w.Code)
		}
		return w
	}
	for i := 0; i < 2; i++ {
		body := get("/").Body.String()
		if !strings.Contains(body, `id="sync-count">500 / 1000 (50%)</span>`) || !strings.Contains(body, "</html>") {
			t.Fatal("Sync progress missing from dashboard")
		}
	}
	var response struct {
		Running      bool   `json:"running"`
		Done         int    `json:"done"`
		Total        int    `json:"total"`
		ProgressText string `json:"progress_text"`
	}
	if err := json.Unmarshal(get("/api/sync").Body.Bytes(), &response); err != nil || !response.Running || response.Done != 500 || response.Total != 1000 || response.ProgressText != "500 / 1000 (50%)" {
		t.Fatalf("Invalid sync API response: %+v, %v", response, err)
	}
	a.syncState.Running = false
	if err := json.Unmarshal(get("/api/sync").Body.Bytes(), &response); err != nil || response.Running || response.ProgressText != "" {
		t.Fatalf("Progress still displayed after sync: %+v, %v", response, err)
	}
}

func TestDashboardFilterCounts(t *testing.T) {
	a, err := newApp(context.Background(), t.TempDir(), newSteamClient())
	if err != nil {
		t.Fatal(err)
	}
	a.config = &Config{SteamID: "76561198000000000", SteamName: "Example", TimeZone: "UTC"}
	a.sessions["test"] = Session{CSRF: "csrf", Expires: time.Now().Add(time.Hour)}
	a.db.Games = map[string]Game{
		"101": {Name: "Completed game", Tracked: true, Known: true, MyTotal: 2, GameTotal: 2},
		"102": {Name: "Another completed game", Tracked: true, Known: true, MyTotal: 3, GameTotal: 3},
		"103": {Name: "Reopened game", Tracked: true, Known: true, EverCompleted: true, MyTotal: 2, GameTotal: 3},
		"104": {Name: "In progress game", Tracked: true, Known: true, MyTotal: 1, GameTotal: 4},
		"105": {Name: "Unknown game", Tracked: true},
		"106": {Name: "Hidden game", Tracked: true, Hidden: true, Known: true, MyTotal: 2, GameTotal: 2},
		"107": {Name: "Untracked game", Known: true, GameTotal: 4},
	}
	req := httptest.NewRequest("GET", "/", nil)
	req.AddCookie(&http.Cookie{Name: "sat_session", Value: "test"})
	w := httptest.NewRecorder()
	a.router().ServeHTTP(w, req)
	if w.Code != 200 || !strings.Contains(w.Body.String(), "</html>") {
		t.Fatalf("Invalid dashboard response: %d", w.Code)
	}
	for _, want := range []string{
		`<span>Tracked games</span>`,
		`<strong>5</strong>`,
		`data-filter="all">All (<span class="filter-count">5</span>)</button>`,
		`data-filter="Completed">Completed (<span class="filter-count">2</span>)</button>`,
		`data-filter="Recomplete">Recomplete (<span class="filter-count">1</span>)</button>`,
		`data-filter="In progress">In progress (<span class="filter-count">1</span>)</button>`,
		`data-filter="Unknown">Unknown (<span class="filter-count">1</span>)</button>`,
		`data-filter="Hidden">Hidden (<span class="filter-count">1</span>)</button>`,
	}{
		if !strings.Contains(w.Body.String(), want) {
			t.Errorf("Missing filter count %s", want)
		}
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
				t.Fatalf("status=%v count=%q, want %v %q", got, count, tt.want, tt.count)
			}
		})
	}
}

func testJPEG(t *testing.T, width, height int) []byte {
	t.Helper()
	var result bytes.Buffer
	if err := jpeg.Encode(&result, image.NewRGBA(image.Rect(0, 0, width, height)), nil); err != nil {
		t.Fatal(err)
	}
	return result.Bytes()
}

type testTransport func(*http.Request) (*http.Response, error)

func (f testTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func testResponse(r *http.Request, code int, data []byte) *http.Response {
	return &http.Response{StatusCode: code, Header: make(http.Header), Body: io.NopCloser(bytes.NewReader(data)), Request: r}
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

func TestScheduleMigrationAndSettings(t *testing.T) {
	dir := t.TempDir()
	c := Config{Version: 1, SteamID: "76561198000000000", SteamName: "Test", APIKey: strings.Repeat("a", 32), TimeZone: "Europe/Amsterdam"}
	setPassword(&c, "test-password-123")
	if err := writeJSON(filepath.Join(dir, "config.json"), diskConfig{Config: c, LegacyAPIKey: c.APIKey}, false); err != nil {
		t.Fatal(err)
	}
	a, err := newApp(context.Background(), dir, newSteamClient())
	if err != nil {
		t.Fatal(err)
	}
	if a.config.intervalHours() != 8 {
		t.Fatal("Upgrade did not default to eight hours")
	}
	if persisted, legacy, err := loadConfig(dir); err != nil || legacy || persisted.SyncInterval == nil || *persisted.SyncInterval != 8 {
		t.Fatal("Missing migrated setting", err)
	}
	a.sessions["test"] = Session{CSRF: "csrf", Expires: time.Now().Add(time.Hour)}
	h := a.router()
	get := httptest.NewRequest("GET", "/settings", nil)
	get.AddCookie(&http.Cookie{Name: "sat_session", Value: "test"})
	page := httptest.NewRecorder()
	h.ServeHTTP(page, get)
	if page.Code != 200 || !strings.Contains(page.Body.String(), "Every 8 hours (default)") || !strings.Contains(page.Body.String(), `name="sync_interval_hours"`) {
		t.Fatal("Missing sync interval setting", page.Code)
	}
	params := url.Values{"csrf": {"csrf"}, "timezone": {"Europe/Amsterdam"}, "current_password": {"test-password-123"}, "sync_interval_hours": {"0"}}
	req := httptest.NewRequest("POST", "/settings", strings.NewReader(params.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.AddCookie(&http.Cookie{Name: "sat_session", Value: "test"})
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != 303 || a.config.intervalHours() != 0 {
		t.Fatal("Disable failed", w.Code)
	}
	b, err := newApp(context.Background(), dir, newSteamClient())
	if err != nil || b.config.intervalHours() != 0 {
		t.Fatal("Disabled setting not preserved", err)
	}
}

func waitFor(t *testing.T, condition func() bool) {
	t.Helper()
	deadline := time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) {
		if condition() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("Timed out waiting for condition")
}

func TestSchedulerRestartAndManualAddAlwaysSync(t *testing.T) {
	var ownedCalls, personalCalls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/ISteamUser/GetPlayerSummaries/v2/":
			fmt.Fprint(w, `{"response":{"players":[{"steamid":"76561198000000000","personaname":"Test"}]}}`)
		case "/IPlayerService/GetOwnedGames/v1/":
			ownedCalls.Add(1)
			fmt.Fprint(w, `{"response":{"game_count":0,"games":[]}}`)
		case "/IPlayerService/GetGameAchievements/v1/":
			fmt.Fprint(w, `{"response":{"schema_hash":1,"achievements":[{"internal_name":"a","internal_key":1},{"internal_name":"b","internal_key":2}]}}`)
		case "/IPlayerService/GetUserAchievements/v1/":
			personalCalls.Add(1)
			fmt.Fprint(w, `{"response":{"schema_hash":1,"achievements":[{"internal_key":1,"unlocked":true,"unlock_time":1767225600}]}}`)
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
	interval := 8
	a.config = &Config{Version: configSchema, PasswordHash: strings.Repeat("b", 64), PasswordSalt: strings.Repeat("c", 64), SteamID: "76561198000000000", TimeZone: "UTC", SyncInterval: &interval, APIKey: strings.Repeat("a", 32)}
	if err := saveConfig(a.dir, a.config, true); err != nil {
		t.Fatal(err)
	}
	a.db.LastSync = timestamp(time.Now().Add(-time.Hour))
	done := make(chan struct{})
	go func() { a.schedule(); close(done) }()
	time.Sleep(60 * time.Millisecond)
	if ownedCalls.Load() != 0 {
		t.Fatal("Recent restart triggered full sync")
	}
	a.mu.Lock()
	a.db.LastSync = timestamp(time.Now().Add(-9 * time.Hour))
	a.mu.Unlock()
	a.wakeScheduler()
	waitFor(t, func() bool { return ownedCalls.Load() == 1 && !a.syncSnapshot().Running })
	a.mu.Lock()
	last := a.db.LastSync
	disabled := 0
	a.config.SyncInterval = &disabled
	a.db.Games["101"] = Game{Name: "Known game", Known: true, MyTotal: 0, GameTotal: 2}
	a.sessions["test"] = Session{CSRF: "csrf", Expires: time.Now().Add(time.Hour)}
	a.mu.Unlock()
	a.wakeScheduler()
	if err := os.WriteFile(filepath.Join(a.dir, "icons", "101.jpg"), testJPEG(t, 32, 32), 0600); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest("POST", "/track", strings.NewReader("csrf=csrf&id=101"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.AddCookie(&http.Cookie{Name: "sat_session", Value: "test"})
	w := httptest.NewRecorder()
	a.router().ServeHTTP(w, req)
	if w.Code != 303 {
		t.Fatal(w.Code)
	}
	waitFor(t, func() bool { return personalCalls.Load() == 1 && !a.syncSnapshot().Running })
	a.mu.Lock()
	g := a.db.Games["101"]
	lastAfter := a.db.LastSync
	a.mu.Unlock()
	if !g.Tracked || g.MyTotal != 1 || lastAfter != last || ownedCalls.Load() != 1 || g.FirstAchievement != "2026-01-01T00:00:00Z" {
		t.Fatalf("Individual add: %+v; last %s", g, lastAfter)
	}
	cancel()
	<-done
}

func TestNextScheduledSync(t *testing.T) {
	a, err := newApp(context.Background(), t.TempDir(), newSteamClient())
	if err != nil {
		t.Fatal(err)
	}
	interval := 8
	a.config = &Config{TimeZone: "Europe/Amsterdam", SyncInterval: &interval, APIKey: strings.Repeat("a", 32)}
	a.db.LastSync = "2026-01-01T00:00:00Z"
	now := time.Date(2026, 1, 1, 1, 0, 0, 0, time.UTC)
	due, enabled := a.nextScheduledLocked(now)
	if !enabled || !due.Equal(time.Date(2026, 1, 1, 8, 0, 0, 0, time.UTC)) {
		t.Fatal(due, enabled)
	}
	tz, err := time.LoadLocation(a.config.TimeZone)
	if err != nil {
		t.Fatal(err)
	}
	if got := a.nextSyncDisplayLocked(tz, now); got != "01/01/2026 09:00:00" {
		t.Fatal(got)
	}
	later := due.Add(syncRetryDelay)
	a.syncRetryAt = later
	if next, _ := a.nextScheduledLocked(due); !next.Equal(later) {
		t.Fatal("Retry backoff ignored", next)
	}
	a.syncState.Running = true
	if got := a.nextSyncDisplayLocked(tz, now); got != "After current sync" {
		t.Fatal(got)
	}
	disabled := 0
	a.config.SyncInterval = &disabled
	if _, enabled := a.nextScheduledLocked(now); enabled || a.nextSyncDisplayLocked(tz, now) != "Disabled" {
		t.Fatal("Disabled schedule was active")
	}
}

func TestCompactSyncSummary(t *testing.T) {
	old := "Synchronization finished: 5 games · 2 with achievements (1 completed, 1 not started) · 1 without achievements · 1 personal data unavailable · 1 support unknown"
	want := "Sync finished: 5 games · 2 with achievements · 1 without achievements · 2 unknown"
	if got := shortSyncMessage(old); got != want {
		t.Fatalf("Got %q, want %q", got, want)
	}
	dir := t.TempDir()
	if err := writeJSON(filepath.Join(dir, "games.json"), Database{Version: 1, LastSummary: old}, false); err != nil {
		t.Fatal(err)
	}
	a, err := newApp(context.Background(), dir, newSteamClient())
	if err != nil {
		t.Fatal(err)
	}
	if a.db.LastSummary != want || a.syncState.Message != want || a.syncSnapshot().FullSummary != want {
		t.Fatal("Saved sync summary was not normalized")
	}
	if got := (SyncState{PersonalUnavailable: 1, SupportUnknown: 2}).UnknownCount(); got != 3 {
		t.Fatal(got)
	}
}

func TestAnnualStatsAccountAndFirstUnlockYears(t *testing.T) {
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	db := Database{AccountCreated: "2018-01-01T00:00:00Z", Games: map[string]Game{
		"101": {Tracked: true, EverCompleted: true, FirstAchievement: "2019-01-01", LastCompleted: "2024-01-01"},
		"102": {Tracked: true, Sets: []AchievementSet{{ID: "base", Base: true, LastCompleted: "2025-01-01"}, {ID: "dlc", LastCompleted: "2026-01-01"}, {ID: "dlc", LastCompleted: "2026-01-01"}}},
		"103": {Tracked: true, Hidden: true, EverCompleted: true, LastCompleted: "2026-01-01"},
		"104": {FirstAchievement: "2020-01-01", LastAchievement: "2024-01-01"},
	}}
	years, unknown, games, sets := annualStatsWithYears(db, time.UTC, now)
	if len(years) != 9 || years[0] != (YearStat{2026, 0, 1}) || years[1] != (YearStat{2025, 1, 0}) || years[3] != (YearStat{2023, 0, 0}) || years[len(years)-1] != (YearStat{2018, 0, 0}) || unknown != 0 || games != 2 || sets != 1 {
		t.Fatalf("Account years: %+v, %d %d %d", years, unknown, games, sets)
	}
	db.AccountCreated = ""
	years, _, _, _ = annualStatsWithYears(db, time.UTC, now)
	if len(years) != 8 || years[len(years)-1].Year != 2019 {
		t.Fatalf("Fallback years: %+v", years)
	}
	db.Games = map[string]Game{"101": {Tracked: true, EverCompleted: true, LastCompleted: "2024-01-01"}}
	years, _, _, _ = annualStatsWithYears(db, time.UTC, now)
	if len(years) != 3 || years[2].Year != 2024 {
		t.Fatal(years)
	}
}

func TestEarliestAchievementDate(t *testing.T) {
	tests := []struct {
		first, next, want string
	}{
		{"", "2026-01-01T00:00:00Z", "2026-01-01T00:00:00Z"},
		{"2026-01-01", "2025-01-01T00:00:00Z", "2025-01-01T00:00:00Z"},
		{"2025-01-01", "2026-01-01T00:00:00Z", "2025-01-01"},
		{"2026-01-01", "", "2026-01-01"},
	}
	for _, tt := range tests {
		if got := earlierDate(tt.first, tt.next); got != tt.want {
			t.Fatalf("earlierDate(%q, %q) = %q, want %q", tt.first, tt.next, got, tt.want)
		}
	}
}

func TestReleaseLinksAndFooter(t *testing.T) {
	tests := []struct {
		channel, body, tag string
	}{
		{"latest", `{"tag_name":"v1.0.0"}`, "v1.0.0"},
		{"beta", `[{"tag_name":"v1.0.0-beta.1","prerelease":true},{"tag_name":"0.4.1"}]`, "v1.0.0-beta.1"},
		{"beta", `[{"tag_name":"v1.0.0-beta.1","prerelease":true},{"tag_name":"1.0.0"}]`, "1.0.0"},
	}
	for _, tt := range tests {
		t.Run(tt.channel+"_"+tt.tag, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				fmt.Fprint(w, tt.body)
			}))
			defer server.Close()
			u := checkRelease(context.Background(), server.Client(), server.URL+"/releases", "0.3.1", tt.channel)
			if u.Error || !u.Available || u.ReleaseLink() != releasePage+"/tag/"+tt.tag {
				t.Fatal(u)
			}
		})
	}
	a, err := newApp(context.Background(), t.TempDir(), newSteamClient())
	if err != nil {
		t.Fatal(err)
	}
	h := a.router()
	get := func(path string, authenticated bool) string {
		req := httptest.NewRequest("GET", path, nil)
		if authenticated {
			req.AddCookie(&http.Cookie{Name: "sat_session", Value: "test"})
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		if w.Code != 200 {
			t.Fatalf("GET %s: %d", path, w.Code)
		}
		return w.Body.String()
	}
	a.update = UpdateInfo{Latest: version, Checked: "2026-01-01T00:00:00Z"}
	check := func(body string) {
		t.Helper()
		for _, want := range []string{`class="update-current">Up to date`, `/img/favicon.svg`, "Not affiliated with Valve or Steam.", "</html>"} {
			if !strings.Contains(body, want) {
				t.Errorf("Missing %q", want)
			}
		}
	}
	check(get("/setup", false))
	a.config = &Config{SteamID: "76561198000000000", TimeZone: "UTC"}
	a.sessions["test"] = Session{CSRF: "csrf", Expires: time.Now().Add(time.Hour)}
	check(get("/login", false))
	check(get("/settings", true))
	check(get("/", true))
	a.update = UpdateInfo{Latest: "1.0.0", Available: true, Checked: "2026-01-01T00:00:00Z", URL: releasePage + "/tag/v1.0.0"}
	if body := get("/", true); !strings.Contains(body, releasePage+"/tag/v1.0.0") || !strings.Contains(body, `class="update-available">Version 1.0.0 available`) {
		t.Fatal("Missing available release link")
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("GET", "/img/favicon.svg", nil))
	if w.Code != 200 || !strings.Contains(w.Header().Get("Content-Type"), "image/svg+xml") {
		t.Fatal("Favicon unavailable", w.Code)
	}
}

func TestDashboardScheduleArtworkAndStats(t *testing.T) {
	a, err := newApp(context.Background(), t.TempDir(), newSteamClient())
	if err != nil {
		t.Fatal(err)
	}
	a.config = &Config{SteamID: "76561198000000000", SteamName: "Example", TimeZone: "UTC", APIKey: strings.Repeat("a", 32)}
	a.sessions["test"] = Session{CSRF: "csrf", Expires: time.Now().Add(time.Hour)}
	a.db.AccountCreated = "2024-01-01"
	a.db.LastSync = "2026-01-01T00:00:00Z"
	a.db.AvatarHash = strings.Repeat("a", 40)
	if err := os.WriteFile(filepath.Join(a.dir, "avatar.jpg"), testJPEG(t, 64, 64), 0600); err != nil {
		t.Fatal(err)
	}
	yes, no := true, false
	a.db.Games["101"] = Game{Name: "Base completed", Tracked: true, Known: true, MyTotal: 1, GameTotal: 2, Sets: []AchievementSet{
		{ID: "0", Base: true, Name: "Base game", Unlocked: 1, Total: 1, OfficialComplete: &yes, LastCompleted: "2025-01-01"},
		{ID: "1", Name: "DLC", Total: 1, OfficialComplete: &no},
	}}
	a.db.Games["102"] = Game{Name: "Incomplete", Tracked: true, Known: true, GameTotal: 1, Sets: []AchievementSet{
		{ID: "0", Base: true, Total: 1, OfficialComplete: &no},
	}}
	req := httptest.NewRequest("GET", "/", nil)
	req.AddCookie(&http.Cookie{Name: "sat_session", Value: "test"})
	w := httptest.NewRecorder()
	a.router().ServeHTTP(w, req)
	body := w.Body.String()
	if w.Code != 200 {
		t.Fatal(w.Code)
	}
	for _, want := range []string{
		`class="steam-complete">Completed`, `1/2 sets`, `class="steam-incomplete">Incomplete`,
		`Base game: 1/1 · 01/01/2025`, `class="empty-year"`, `>2024</th>`,
		`id="next-sync">Next scheduled sync:`, `class="account-avatar"`, `title="Refresh"`, `</html>`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("Missing %q", want)
		}
	}
	for _, unwanted := range []string{"0/1 set", "1/1 set", "1 achievement sets", `action="/refresh-icon"`} {
		if strings.Contains(body, unwanted) {
			t.Errorf("Redundant single-set label: %q", unwanted)
		}
	}
}

func TestDatabaseSchemaMigration(t *testing.T) {
	dir := t.TempDir()
	c := Config{Version: 1, SteamID: "76561198000000000", SteamName: "Old account name", APIKey: strings.Repeat("a", 32), PasswordHash: strings.Repeat("b", 64), PasswordSalt: strings.Repeat("c", 64), TimeZone: "Europe/Amsterdam"}
	if err := writeJSON(filepath.Join(dir, "config.json"), diskConfig{Config: c, LegacyAPIKey: c.APIKey}, false); err != nil {
		t.Fatal(err)
	}
	const rawDB = `{
		"schema_version": 1,
		"last_sync": "2026-01-01T00:00:00Z",
		"last_summary": "Sync finished with warnings: 4 games · 3 with achievements (1 completed, 1 not started) · 0 without achievements · 1 unknown",
		"account_created": "2020-01-01T00:00:00Z",
		"profile_name": "Updated account name",
		"games": {
			"101": {"name":"Hidden historical game","name_override":true,"discovery":"manual","my_total":2,"game_total":3,"counts_known":true,"unlocked_known":true,"total_known":true,"tracked":true,"hidden":true,"achievement_source":"modern","ever_completed":true,"last_completed":"2025-01-01","first_achievement":"2024-01-01","last_achievement":"2026-01-01","steam_complete":false,"sets":[{"id":"0","name":"Base game","base":true,"unlocked":2,"total":2,"last_completed":"2025-01-01","steam_complete":true,"steam_eligible":true},{"id":"1","name":"DLC","base":false,"unlocked":0,"total":1,"steam_complete":false,"steam_eligible":true}]},
			"102": {"name":"Unknown personal counts","my_total":0,"game_total":8,"counts_known":false,"total_known":true,"tracked":false,"ever_completed":false,"achievement_source":"legacy"},
			"103": {"name":"Historical no sets","my_total":1,"game_total":1,"counts_known":true,"tracked":true,"ever_completed":true,"last_completed":"2026-01-01","steam_complete":true},
			"104": {"name":"Stale group data","my_total":0,"game_total":2,"counts_known":true,"tracked":true,"ever_completed":false,"sets_stale":true,"steam_complete":true,"sets":[{"id":"0","name":"Base game","base":true,"unlocked":2,"total":2,"steam_complete":true}]}
		}
	}`
	if err := os.WriteFile(filepath.Join(dir, "games.json"), []byte(rawDB), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(dir, "icons"), 0700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"101.jpg", "102.jpg", "999.jpg", ".sat-123456", ".sat-user-notes", "unrelated.jpg"} {
		if err := os.WriteFile(filepath.Join(dir, "icons", name), testJPEG(t, 32, 32), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, ".sat-123456"), []byte("Unfinished write"), 0600); err != nil {
		t.Fatal(err)
	}
	a, err := newApp(context.Background(), dir, newSteamClient())
	if err != nil {
		t.Fatal(err)
	}
	if a.config.SteamName != "Updated account name" || a.config.APIKey != c.APIKey || a.config.PasswordHash != c.PasswordHash || a.config.PasswordSalt != c.PasswordSalt {
		t.Fatal("Configuration migration changed credentials or lost profile name")
	}
	var saved struct {
		Version int                                   `json:"schema_version"`
		Games   map[string]map[string]json.RawMessage `json:"games"`
	}
	dbBytes, err := os.ReadFile(filepath.Join(dir, "games.json"))
	if err != nil {
		t.Fatal(err)
	}
	for _, field := range []string{`"achievement_source"`, `"steam_eligible"`, `"profile_name"`, `"unlocked_known"`} {
		if bytes.Contains(dbBytes, []byte(field)) {
			t.Fatal("Obsolete field persisted", field)
		}
	}
	if err := json.Unmarshal(dbBytes, &saved); err != nil || saved.Version != databaseSchema {
		t.Fatal("Database migration failed", err)
	}
	if _, exists := saved.Games["101"]["steam_complete"]; exists {
		t.Fatal("Duplicate game-level status persisted")
	}
	if _, exists := saved.Games["101"]["total_known"]; exists {
		t.Fatal("Duplicate count flag persisted")
	}
	if _, exists := saved.Games["102"]["total_known"]; !exists {
		t.Fatal("Partial count flag lost")
	}
	g := a.db.Games["101"]
	status, sets := g.OfficialStatus()
	if !g.Hidden || !g.NameOverride || !g.Tracked || g.Status() != "Recomplete" || status == nil || !*status || sets != "1/2 sets" || g.LastCompleted != "2025-01-01" || g.FirstAchievement != "2024-01-01" {
		t.Fatal("Historical state lost")
	}
	if status, _ := a.db.Games["103"].OfficialStatus(); status == nil || !*status {
		t.Fatal("Older game-only status lost")
	}
	if status, _ := a.db.Games["104"].OfficialStatus(); status != nil {
		t.Fatal("Stale status became authoritative")
	}
	if !a.db.Games["102"].HasTotal() || a.db.Games["102"].HasUnlocked() {
		t.Fatal("Partial count changed")
	}
	if got := a.db.LastSummary; got != "Sync finished with warnings: 4 games · 3 with achievements · 0 without achievements · 1 unknown" {
		t.Fatal(got)
	}
	backup, err := os.ReadFile(filepath.Join(dir, "games.json.bak"))
	if err != nil || string(backup) != rawDB {
		t.Fatal("Migration backup not preserved", err)
	}
	for _, file := range []string{"icons/101.jpg", "icons/102.jpg", "icons/unrelated.jpg", "icons/.sat-user-notes"} {
		if _, err := os.Stat(filepath.Join(dir, file)); err != nil {
			t.Fatal("Unexpected removal", file, err)
		}
	}
	for _, file := range []string{"icons/999.jpg", "icons/.sat-123456", ".sat-123456"} {
		if _, err := os.Stat(filepath.Join(dir, file)); !os.IsNotExist(err) {
			t.Fatal("Obsolete file not removed", file, err)
		}
	}
	b, err := newApp(context.Background(), dir, newSteamClient())
	if err != nil || !reflect.DeepEqual(b.db, a.db) || b.config.SteamName != a.config.SteamName {
		t.Fatal("Volume restart lost state", err)
	}
	backup, err = os.ReadFile(filepath.Join(dir, "games.json.bak"))
	if err != nil || string(backup) != rawDB {
		t.Fatal("Restart replaced migration backup", err)
	}
}

func TestHousekeepingWithoutDatabase(t *testing.T) {
	dir := t.TempDir()
	if err := prepareDataDir(dir); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "icons", "101.jpg")
	if err := os.WriteFile(path, testJPEG(t, 32, 32), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := newApp(context.Background(), dir, newSteamClient()); err != nil {
		t.Fatal(err)
	}
	if !validCachedIcon(path) {
		t.Fatal("Icon removed without a database")
	}
}

const testAPIKey = "0123456789abcdef0123456789abcdef"
const testPassword = "SAT-test-password-2026"

func credentialFixture(t *testing.T, dir string, legacy bool) Config {
	t.Helper()
	hours := 8
	c := Config{Version: configSchema, SteamID: "76561198000000000", SteamName: "Old account name", APIKey: testAPIKey, TimeZone: "Europe/Amsterdam", SyncInterval: &hours}
	setPassword(&c, testPassword)
	if legacy {
		c.Version = 1
		if err := writeJSON(filepath.Join(dir, "config.json"), diskConfig{Config: c, LegacyAPIKey: c.APIKey}, false); err != nil {
			t.Fatal(err)
		}
	} else if err := saveConfig(dir, &c, true); err != nil {
		t.Fatal(err)
	}
	return c
}

func TestCredentialEncryptionAndAuthentication(t *testing.T) {
	key := bytes.Repeat([]byte{7}, 32)
	a, err := encryptAPIKey(key, testAPIKey)
	if err != nil {
		t.Fatal(err)
	}
	b, err := encryptAPIKey(key, testAPIKey)
	if err != nil || a == b || strings.Contains(a, testAPIKey) {
		t.Fatal("Encryption failed to use fresh nonces", err)
	}
	if decoded, err := decryptAPIKey(key, a); err != nil || decoded != testAPIKey {
		t.Fatal("Round trip failed", err)
	}
	if _, err := decryptAPIKey(bytes.Repeat([]byte{9}, 32), a); err == nil {
		t.Fatal("Wrong key accepted")
	}
	payload, err := base64.RawStdEncoding.DecodeString(strings.TrimPrefix(a, "v1:"))
	if err != nil {
		t.Fatal(err)
	}
	payload[len(payload)-1] ^= 1
	if _, err := decryptAPIKey(key, "v1:"+base64.RawStdEncoding.EncodeToString(payload)); err == nil {
		t.Fatal("Tampering accepted")
	}
	for _, invalid := range []string{"", "v1:", "v2:example", "v1:!"} {
		if _, err := decryptAPIKey(key, invalid); err == nil {
			t.Fatal("Invalid ciphertext accepted")
		}
	}
}

func TestLostSecretRecoveryThroughAuthenticatedSettings(t *testing.T) {
	dir := t.TempDir()
	old := credentialFixture(t, dir, false)
	oldKey, err := os.ReadFile(filepath.Join(dir, "secret.key"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(dir, "secret.key")); err != nil {
		t.Fatal(err)
	}
	newKey := strings.Repeat("d", 32)
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.URL.Query().Get("key") != newKey {
			t.Error("Incorrect key sent to Steam")
		}
		if r.URL.Path == "/IPlayerService/GetOwnedGames/v1/" {
			fmt.Fprint(w, `{"response":{"game_count":0,"games":[]}}`)
			return
		}
		w.WriteHeader(404)
	}))
	defer server.Close()
	a, err := newApp(context.Background(), dir, &SteamClient{base: server.URL, client: server.Client()})
	if err != nil || !a.configured() || a.config.APIKey != "" || !verifyPassword(*a.config, testPassword) {
		t.Fatal("Missing secret prevented login", err)
	}
	if _, ok := a.nextScheduledLocked(time.Now()); ok || a.startSync("") {
		t.Fatal("Sync attempted without a key")
	}
	if _, err := os.Stat(filepath.Join(dir, "secret.key")); !os.IsNotExist(err) {
		t.Fatal("Restart silently replaced missing secret")
	}
	a.sessions["test"] = Session{CSRF: "csrf", Expires: time.Now().Add(time.Hour)}
	req := httptest.NewRequest("GET", "/settings", nil)
	req.AddCookie(&http.Cookie{Name: "sat_session", Value: "test"})
	w := httptest.NewRecorder()
	a.router().ServeHTTP(w, req)
	if w.Code != 200 || !strings.Contains(w.Body.String(), "Steam API key unavailable") || !strings.Contains(w.Body.String(), "API key required") {
		t.Fatal("Credential recovery message not displayed", w.Code)
	}
	if report := a.diagnose(context.Background(), *a.config, "101"); len(report) != 1 || report[0].Result != credentialNotice || calls.Load() != 0 {
		t.Fatal("Diagnostics attempted to use missing credentials")
	}
	post := func(password string) *httptest.ResponseRecorder {
		form := url.Values{"csrf": {"csrf"}, "timezone": {"Europe/Amsterdam"}, "current_password": {password}, "api_key": {newKey}, "sync_interval_hours": {"8"}}
		req := httptest.NewRequest("POST", "/settings", strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.AddCookie(&http.Cookie{Name: "sat_session", Value: "test"})
		w := httptest.NewRecorder()
		a.router().ServeHTTP(w, req)
		return w
	}
	if w := post("incorrect"); w.Code != 400 || calls.Load() != 0 {
		t.Fatal("Unauthenticated recovery accepted", w.Code)
	}
	if w := post(testPassword); w.Code != 303 || calls.Load() != 1 {
		t.Fatal("Authenticated recovery failed", w.Code, w.Body.String())
	}
	c, _, err := loadConfig(dir)
	if err != nil || c.APIKey != newKey || c.PasswordHash != old.PasswordHash || !verifyPassword(c, testPassword) {
		t.Fatal("Replacement not persisted", err)
	}
	secret, err := os.ReadFile(filepath.Join(dir, "secret.key"))
	if err != nil || bytes.Equal(secret, oldKey) {
		t.Fatal("New secret not generated", err)
	}
	if _, ok := a.nextScheduledLocked(time.Now()); !ok {
		t.Fatal("Scheduler did not resume")
	}
}

func TestSecretCorruptionDoesNotOverwriteCiphertext(t *testing.T) {
	dir := t.TempDir()
	credentialFixture(t, dir, false)
	path := filepath.Join(dir, "config.json")
	before, _ := os.ReadFile(path)
	if err := os.WriteFile(filepath.Join(dir, "secret.key"), []byte("invalid"), 0600); err != nil {
		t.Fatal(err)
	}
	a, err := newApp(context.Background(), dir, newSteamClient())
	if err != nil || a.config.APIKey != "" || a.syncState.Message != credentialNotice {
		t.Fatal("Bad key not handled safely", err)
	}
	after, _ := os.ReadFile(path)
	key, _ := os.ReadFile(filepath.Join(dir, "secret.key"))
	if !bytes.Equal(before, after) || string(key) != "invalid" {
		t.Fatal("Recovery altered data before authentication")
	}
}

func TestCredentialMigrationAndPersistentVolume(t *testing.T) {
	dir := t.TempDir()
	original := credentialFixture(t, dir, true)
	a, err := newApp(context.Background(), dir, newSteamClient())
	if err != nil || a.config.APIKey != testAPIKey || a.config.Version != configSchema || a.config.PasswordHash != original.PasswordHash || a.config.PasswordSalt != original.PasswordSalt {
		t.Fatal("Credential migration failed", err)
	}
	for _, name := range []string{"config.json", "secret.key"} {
		info, err := os.Stat(filepath.Join(dir, name))
		if err != nil || info.Mode().Perm() != 0600 {
			t.Fatal("Insecure file mode", name, err)
		}
	}
	configPath := filepath.Join(dir, "config.json")
	before, err := os.ReadFile(configPath)
	if err != nil || bytes.Contains(before, []byte(testAPIKey)) || bytes.Contains(before, []byte(`"steam_api_key"`)) || !bytes.Contains(before, []byte(`"steam_api_key_encrypted"`)) {
		t.Fatal("Plaintext key persisted", err)
	}
	if _, err := os.Stat(configPath + ".bak"); !os.IsNotExist(err) {
		t.Fatal("Migration created plaintext configuration backup", err)
	}
	key, err := os.ReadFile(filepath.Join(dir, "secret.key"))
	if err != nil || len(key) != secretKeySize {
		t.Fatal("Missing persistent secret", err)
	}
	b, err := newApp(context.Background(), dir, newSteamClient())
	if err != nil || b.config.APIKey != testAPIKey || !verifyPassword(*b.config, testPassword) {
		t.Fatal("Volume restart lost credentials", err)
	}
	after, err := os.ReadFile(configPath)
	if err != nil || !bytes.Equal(before, after) {
		t.Fatal("Restart unnecessarily rewrote credentials", err)
	}
	key2, err := os.ReadFile(filepath.Join(dir, "secret.key"))
	if err != nil || !bytes.Equal(key, key2) {
		t.Fatal("Restart changed the persistent secret", err)
	}
	c := *b.config
	c.TimeZone = "UTC"
	if err := saveConfig(dir, &c, false); err != nil || c.EncryptedAPIKey != b.config.EncryptedAPIKey {
		t.Fatal("Non-secret setting changed ciphertext", err)
	}
}

func TestUpgradeFromV010(t *testing.T) {
	dir := t.TempDir()
	const rawConfig = `{
		"schema_version": 1,
		"steam_id": "76561198000000000",
		"steam_name": "Original account",
		"steam_api_key": "0123456789abcdef0123456789abcdef",
		"password_salt": "abababababababababababababababababababababababababababababababab",
		"password_hash": "6303424f75d12fd56e10e63e3b287a2fdd114a393b195a9595cf390c2c992b44",
		"time_zone": "Europe/Amsterdam"
	}`
	const rawDB = `{
		"schema_version": 1,
		"last_sync": "2026-01-01T00:00:00Z",
		"games": {
			"101": {"name":"Completed game","my_total":10,"game_total":10,"counts_known":true,"tracked":true,"ever_completed":true,"last_achievement":"2026-01-01","last_completed":"2026-01-01","steam_complete":true},
			"102": {"name":"Reopened game","my_total":10,"game_total":12,"counts_known":true,"tracked":true,"ever_completed":true,"last_achievement":"2025-01-01","last_completed":"2025-01-01","sync_warning":"Partial definitions"},
			"103": {"name":"Unavailable game","my_total":0,"game_total":5,"counts_known":false,"total_known":true,"tracked":true,"ever_completed":false,"sync_error":"Personal data unavailable"},
			"104": {"name":"Untracked game","my_total":0,"game_total":3,"counts_known":true,"tracked":false,"ever_completed":false}
		}
	}`
	for name, data := range map[string]string{"config.json": rawConfig, "games.json": rawDB} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Mkdir(filepath.Join(dir, "icons"), 0700); err != nil {
		t.Fatal(err)
	}
	icon := testJPEG(t, 32, 32)
	if err := os.WriteFile(filepath.Join(dir, "icons", "101.jpg"), icon, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "icons", "102.jpg"), testJPEG(t, 184, 69), 0600); err != nil {
		t.Fatal(err)
	}
	a, err := newApp(context.Background(), dir, newSteamClient())
	if err != nil {
		t.Fatal(err)
	}
	c := *a.config
	if c.Version != configSchema || c.APIKey != testAPIKey || c.SteamName != "Original account" || c.TimeZone != "Europe/Amsterdam" || c.intervalHours() != defaultSyncInterval || !verifyPassword(c, testPassword) {
		t.Fatal("Direct upgrade changed account, password or default settings")
	}
	if c.PasswordHash != "6303424f75d12fd56e10e63e3b287a2fdd114a393b195a9595cf390c2c992b44" || c.PasswordSalt != strings.Repeat("ab", 32) {
		t.Fatal("Original password hash or salt changed")
	}
	if a.db.Version != databaseSchema || a.db.LastSync != "2026-01-01T00:00:00Z" || len(a.db.Games) != 4 {
		t.Fatal("Original database was not migrated")
	}
	completed := a.db.Games["101"]
	official, _ := completed.OfficialStatus()
	if !completed.Complete() || !completed.Tracked || !completed.EverCompleted || completed.LastAchievement != "2026-01-01" || completed.LastCompleted != "2026-01-01" || official == nil || !*official {
		t.Fatal("Completed history changed")
	}
	reopened := a.db.Games["102"]
	if reopened.Status() != "Recomplete" || !reopened.Tracked || reopened.MyTotal != 10 || reopened.GameTotal != 12 || reopened.LastCompleted != "2025-01-01" || reopened.Warning != "Partial definitions" {
		t.Fatal("Recompletion history changed")
	}
	unavailable := a.db.Games["103"]
	if unavailable.HasUnlocked() || !unavailable.HasTotal() || unavailable.GameTotal != 5 || unavailable.Error != "Personal data unavailable" || !unavailable.Tracked {
		t.Fatal("Partial counts or unavailable status changed")
	}
	if untracked := a.db.Games["104"]; untracked.Tracked || !untracked.Known || untracked.GameTotal != 3 {
		t.Fatal("Untracked game changed")
	}
	cached, err := os.ReadFile(filepath.Join(dir, "icons", "101.jpg"))
	if err != nil || !bytes.Equal(cached, icon) {
		t.Fatal("Valid cached icon was changed", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "icons", "102.jpg")); !os.IsNotExist(err) {
		t.Fatal("Invalid icon was not removed", err)
	}
	backup, err := os.ReadFile(filepath.Join(dir, "games.json.bak"))
	if err != nil || string(backup) != rawDB {
		t.Fatal("Original database backup was not preserved", err)
	}
	disk, err := os.ReadFile(filepath.Join(dir, "config.json"))
	if err != nil || bytes.Contains(disk, []byte(testAPIKey)) || bytes.Contains(disk, []byte(`"steam_api_key"`)) || !bytes.Contains(disk, []byte(`"steam_api_key_encrypted"`)) {
		t.Fatal("Legacy key was not migrated to encrypted storage", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "config.json.bak")); !os.IsNotExist(err) {
		t.Fatal("Plaintext configuration backup was created", err)
	}
	restarted, err := newApp(context.Background(), dir, newSteamClient())
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(*restarted.config, c) || !reflect.DeepEqual(restarted.db, a.db) {
		t.Fatal("Restart after direct upgrade changed saved state")
	}
}

func TestMigrationRejectsUnsupportedDatabase(t *testing.T) {
	dir := t.TempDir()
	credentialFixture(t, dir, true)
	configPath := filepath.Join(dir, "config.json")
	original, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatal(err)
	}
	for _, raw := range []string{
		`{"schema_version":999,"games":{}}`,
		`{"schema_version":1,"games":`,
	} {
		dbPath := filepath.Join(dir, "games.json")
		if err := os.WriteFile(dbPath, []byte(raw), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := newApp(context.Background(), dir, newSteamClient()); err == nil {
			t.Fatal("Invalid or unsupported database accepted")
		}
		saved, err := os.ReadFile(dbPath)
		if err != nil || string(saved) != raw {
			t.Fatal("Rejected database was overwritten", err)
		}
		saved, err = os.ReadFile(configPath)
		if err != nil || !bytes.Equal(saved, original) {
			t.Fatal("Configuration changed despite failed database load", err)
		}
		if _, err := os.Stat(filepath.Join(dir, "secret.key")); !os.IsNotExist(err) {
			t.Fatal("Unexpected key created during failed migration", err)
		}
	}
}

func TestMigrationRejectsInvalidLegacyConfig(t *testing.T) {
	for _, tt := range []struct {
		name, key string
		version   int
	}{
		{"Unsupported schema", testAPIKey, 999},
		{"Invalid plaintext key", "invalid", 1},
		{"Missing plaintext key", "", 1},
	} {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			c := Config{Version: tt.version, SteamID: "76561198000000000", TimeZone: "UTC", PasswordSalt: strings.Repeat("a", 64), PasswordHash: strings.Repeat("b", 64)}
			path := filepath.Join(dir, "config.json")
			if err := writeJSON(path, diskConfig{Config: c, LegacyAPIKey: tt.key}, false); err != nil {
				t.Fatal(err)
			}
			before, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := newApp(context.Background(), dir, newSteamClient()); err == nil {
				t.Fatal("Invalid configuration accepted")
			}
			after, err := os.ReadFile(path)
			if err != nil || !bytes.Equal(before, after) {
				t.Fatal("Rejected configuration was overwritten", err)
			}
			if _, err := os.Stat(filepath.Join(dir, "secret.key")); !os.IsNotExist(err) {
				t.Fatal("Unexpected replacement key", err)
			}
		})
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
		if r.Method != http.MethodGet {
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

func TestProtectedRoutes(t *testing.T) {
	a, err := newApp(context.Background(), t.TempDir(), newSteamClient())
	if err != nil {
		t.Fatal(err)
	}
	a.config = &Config{SteamID: "76561198000000000", SteamName: "Example", TimeZone: "UTC", APIKey: testAPIKey}
	a.sessions["test"] = Session{CSRF: "csrf", Expires: time.Now().Add(time.Hour)}
	a.sessions["expired"] = Session{CSRF: "expired", Expires: time.Now().Add(-time.Hour)}
	const privateData = "Private test fixture"
	for _, name := range []string{"config.json", "config.json.bak", "games.json", "games.json.bak", "secret.key"} {
		if err := os.WriteFile(filepath.Join(a.dir, name), []byte(privateData), 0600); err != nil {
			t.Fatal(err)
		}
	}
	icon := testJPEG(t, 32, 32)
	for _, name := range []string{"icons/101.jpg", "avatar.jpg"} {
		if err := os.WriteFile(filepath.Join(a.dir, name), icon, 0600); err != nil {
			t.Fatal(err)
		}
	}
	h := a.router()
	get := func(path, session string) *httptest.ResponseRecorder {
		req := httptest.NewRequest("GET", path, nil)
		if session != "" {
			req.AddCookie(&http.Cookie{Name: "sat_session", Value: session})
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		return w
	}
	for _, path := range []string{
		"/config.json", "/config.json.bak", "/games.json", "/games.json.bak", "/secret.key",
		"/data/config.json", "/data/games.json", "/data/secret.key",
		"/web/dashboard.html", "/shared.html", "/svg/favicon.svg", "/data/timezones.json",
	} {
		for _, session := range []string{"", "test"} {
			w := get(path, session)
			if w.Code != http.StatusNotFound || strings.Contains(w.Body.String(), privateData) {
				t.Errorf("Private or obsolete path accessible: %s (%d)", path, w.Code)
			}
		}
	}
	for _, path := range []string{"/", "/settings", "/api/sync", "/export", "/icons/101.jpg", "/avatar.jpg"} {
		w := get(path, "")
		if w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/login" || w.Header().Get("Cache-Control") != "no-store" {
			t.Errorf("Unauthenticated route was not protected: %s (%d)", path, w.Code)
		}
	}
	if w := get("/", "expired"); w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/login" {
		t.Fatal("Expired session accepted", w.Code)
	}
	if _, ok := a.sessions["expired"]; ok {
		t.Fatal("Expired session was not removed")
	}
	for _, path := range []string{"/icons/101.jpg", "/avatar.jpg"} {
		w := get(path, "test")
		if w.Code != http.StatusOK || !bytes.Equal(w.Body.Bytes(), icon) || w.Header().Get("Cache-Control") != "private, no-cache" {
			t.Errorf("Authenticated icon unavailable: %s (%d)", path, w.Code)
		}
	}
	if w := get("/icons/not-a-game.jpg", "test"); w.Code != http.StatusNotFound {
		t.Fatal("Invalid icon path accepted", w.Code)
	}
	for _, path := range []string{"/settings", "/logout", "/sync", "/track", "/diagnostics", "/hide", "/rename", "/import"} {
		req := httptest.NewRequest("POST", path, strings.NewReader("csrf=invalid"))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.AddCookie(&http.Cookie{Name: "sat_session", Value: "test"})
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		if w.Code != http.StatusForbidden {
			t.Errorf("Invalid CSRF accepted: %s (%d)", path, w.Code)
		}
	}
	req := httptest.NewRequest("POST", "/refresh-icon", strings.NewReader("csrf=csrf&id=101"))
	req.AddCookie(&http.Cookie{Name: "sat_session", Value: "test"})
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusNotFound {
		t.Fatal("Separate icon refresh route still exists", w.Code)
	}
}

func TestLoginSessionLifecycle(t *testing.T) {
	dir := t.TempDir()
	credentialFixture(t, dir, false)
	a, err := newApp(context.Background(), dir, newSteamClient())
	if err != nil {
		t.Fatal(err)
	}
	h := a.router()
	login := func(password string) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest("GET", "/login", nil)
		req.Header.Set("X-Forwarded-Proto", "https")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		if w.Code != http.StatusOK {
			t.Fatal("Login page unavailable", w.Code)
		}
		form := testCookie(t, w, "sat_form")
		if !form.Secure || !form.HttpOnly || form.SameSite != http.SameSiteLaxMode {
			t.Fatal("Missing or insecure login form cookie")
		}
		values := url.Values{"csrf": {form.Value}, "password": {password}}
		req = testFormRequest("/login", values, form)
		req.Header.Set("X-Forwarded-Proto", "https")
		w = httptest.NewRecorder()
		h.ServeHTTP(w, req)
		return w
	}
	if w := login("Incorrect password"); w.Code != http.StatusUnauthorized || len(a.sessions) != 0 {
		t.Fatal("Incorrect password accepted", w.Code)
	}
	w := login(testPassword)
	if w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/" {
		t.Fatal("Correct password rejected", w.Code)
	}
	session := testCookie(t, w, "sat_session")
	if !session.HttpOnly || !session.Secure || session.SameSite != http.SameSiteLaxMode || session.MaxAge != 86400 {
		t.Fatal("Missing or insecure session cookie")
	}
	s, ok := a.sessions[session.Value]
	if !ok || s.CSRF == "" {
		t.Fatal("Session was not created")
	}
	req := testFormRequest("/logout", url.Values{"csrf": {s.CSRF}}, session)
	w = httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/login" || len(a.sessions) != 0 {
		t.Fatal("Logout did not invalidate session", w.Code)
	}
	req = httptest.NewRequest("GET", "/", nil)
	req.AddCookie(session)
	w = httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/login" {
		t.Fatal("Logged-out session was reusable", w.Code)
	}
}

func TestLoginRateLimit(t *testing.T) {
	a, err := newApp(context.Background(), t.TempDir(), newSteamClient())
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 8; i++ {
		if !a.rateLimitLogin() {
			t.Fatal("Rate limit rejected a permitted attempt", i+1)
		}
	}
	if a.rateLimitLogin() {
		t.Fatal("Ninth attempt was not limited")
	}
	a.loginWindow = time.Now().Add(-time.Minute - time.Second)
	if !a.rateLimitLogin() || a.loginAttempts != 1 {
		t.Fatal("Rate limit did not reset after one minute")
	}
}

func TestCSVValidationAndFormulaProtection(t *testing.T) {
	header := "Game,App ID,My total,Game total,Last achievement\n"
	for _, tt := range []struct {
		name, input string
	}{
		{"Empty CSV", ""},
		{"Missing required columns", "Game,App ID\nGame,101\n"},
		{"Invalid App ID", header + "Game,0,1,1,2026-01-01\n"},
		{"Negative count", header + "Game,101,-1,1,2026-01-01\n"},
		{"Invalid total", header + "Game,101,2,1,2026-01-01\n"},
		{"Excessive total", header + "Game,101,1,10000001,2026-01-01\n"},
		{"Invalid date", header + "Game,101,1,1,01/01/2026\n"},
		{"Malformed CSV", header + "\"Game,101,1,1,2026-01-01\n"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if _, err := parseCSV(strings.NewReader(tt.input)); err == nil {
				t.Fatal("Invalid CSV accepted")
			}
		})
	}
	for _, name := range []string{"=1+1", "+Game", "-Game", "@Game", "Game with comma, and é"} {
		db := Database{Games: map[string]Game{"101": {Name: name, Tracked: true, Known: true, MyTotal: 1, GameTotal: 2, LastAchievement: "2026-01-01"}}}
		var out strings.Builder
		if err := exportCSV(&out, db, time.UTC); err != nil {
			t.Fatal(err)
		}
		if unsafeCSV(name) && !strings.Contains(out.String(), "'"+name) {
			t.Errorf("Unprotected formula-like game name: %q", name)
		}
		rows, err := parseCSV(strings.NewReader(out.String()))
		if err != nil || len(rows) != 1 || rows[0].Name != name || rows[0].Date != "2026-01-01" {
			t.Fatalf("CSV round trip failed for %q: %+v, %v", name, rows, err)
		}
	}
	for _, alias := range []string{
		"Game,App ID,My total,Game total,Last achievement",
		"Name,ID,My Total,Game Total,Date of Last Achievement",
		"Title,ID,My Achievements,Total Achievements,Date",
	} {
		rows, err := parseCSV(strings.NewReader(alias + "\nGame,101,1,2,2026-01-01T01:00:00+01:00\n"))
		if err != nil || len(rows) != 1 || rows[0].Date != "2026-01-01T00:00:00Z" {
			t.Errorf("CSV header compatibility failed for %q: %+v, %v", alias, rows, err)
		}
	}
}

func TestInterfaceCopyAndArtwork(t *testing.T) {
	a, err := newApp(context.Background(), t.TempDir(), newSteamClient())
	if err != nil {
		t.Fatal(err)
	}
	h := a.router()
	get := func(path string, authenticated bool) string {
		t.Helper()
		req := httptest.NewRequest("GET", path, nil)
		if authenticated {
			req.AddCookie(&http.Cookie{Name: "sat_session", Value: "test"})
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "</html>") {
			t.Fatal("Incomplete page", path, w.Code)
		}
		return w.Body.String()
	}
	setup := get("/setup", false)
	for _, want := range []string{`<h1>Set up</h1>`, `Open Steam API`, "Don't use your Steam password.", `id="timezones"`} {
		if !strings.Contains(setup, want) {
			t.Errorf("Missing setup text: %q", want)
		}
	}
	a.config = &Config{SteamID: "76561198000000000", SteamName: "Example", TimeZone: "UTC", APIKey: testAPIKey}
	a.sessions["test"] = Session{CSRF: "csrf", Expires: time.Now().Add(time.Hour)}
	login := get("/login", false)
	if strings.Contains(login, `id="timezones"`) {
		t.Fatal("Unnecessary time zone datalist on login page")
	}
	settings := get("/settings", true)
	for _, want := range []string{`aria-label="Back to dashboard"`, "/img/bootstrap-icons.svg#arrow-left", `<h1 class="mb-0">Settings</h1>`, `id="test-connection-label">Test</span>`, `id="timezones"`} {
		if !strings.Contains(settings, want) {
			t.Errorf("Missing settings content: %q", want)
		}
	}
	yes, no := true, false
	a.db.Games = map[string]Game{
		"101": {Name: "Single complete", Tracked: true, Known: true, MyTotal: 1, GameTotal: 1, IconAttempt: "2026-01-01T00:00:00Z", Sets: []AchievementSet{{ID: "0", Base: true, Total: 1, Unlocked: 1, OfficialComplete: &yes}}},
		"102": {Name: "Single incomplete", Tracked: true, Known: true, GameTotal: 1, IconError: "Icon <unavailable>", Sets: []AchievementSet{{ID: "0", Base: true, Total: 1, OfficialComplete: &no}}},
		"103": {Name: "Single unknown", Tracked: true, Known: true, GameTotal: 1, Sets: []AchievementSet{{ID: "0", Base: true, Total: 1}}},
		"104": {Name: "Multiple sets", Tracked: true, Known: true, MyTotal: 1, GameTotal: 2, Sets: []AchievementSet{{ID: "0", Base: true, Total: 1, Unlocked: 1, OfficialComplete: &yes}, {ID: "1", Total: 1, OfficialComplete: &no}}},
	}
	if err := os.WriteFile(filepath.Join(a.dir, "icons", "101.jpg"), testJPEG(t, 32, 32), 0600); err != nil {
		t.Fatal(err)
	}
	body := get("/", true)
	if strings.Count(body, `class="steam-set-count"`) != 1 || !strings.Contains(body, `class="steam-set-count">1/2 sets`) || !strings.Contains(body, "Supported columns: Game, App ID, My total, Game total, Last achievement. Dates must be YYYY-MM-DD or ISO timestamps.") {
		t.Fatal("Dashboard set counts or import instructions changed")
	}
	match := regexp.MustCompile(`src="(/icons/101\.jpg[^"]*)"`).FindStringSubmatch(body)
	if len(match) != 2 {
		t.Fatal("Cached icon missing")
	}
	address, err := url.Parse(html.UnescapeString(match[1]))
	if err != nil || address.Query().Get("v") != "2026-01-01T00:00:00Z" {
		t.Fatal("Icon cache-busting timestamp missing", err)
	}
  if !strings.Contains(body, `title="Icon &lt;unavailable&gt;"`) {
      t.Error("Icon error tooltip missing or unescaped")
  }
  if !strings.Contains(body, `title="Steam-recognized game completion"`) {
      t.Error("Steam status tooltip missing")
  }
  if !strings.Contains(body, `title="Refresh"`) {
      t.Error("Refresh tooltip missing")
  }
}

func TestSetupValidation(t *testing.T) {
	a, err := newApp(context.Background(), t.TempDir(), newSteamClient())
	if err != nil {
		t.Fatal(err)
	}
	h := a.router()
	for _, tt := range []struct {
		name, field, value, message string
		code                        int
	}{
		{"Invalid CSRF", "csrf", "invalid", "Invalid setup form", http.StatusForbidden},
		{"Invalid key", "api_key", "invalid", "Enter a valid 32-character Steam Web API key.", http.StatusBadRequest},
		{"Short password", "password", "short", "Use a password of at least 12 characters.", http.StatusBadRequest},
		{"Mismatched passwords", "confirm", "Different password", "Passwords do not match.", http.StatusBadRequest},
		{"Invalid time zone", "timezone", "Invalid/Zone", "Use a valid time zone", http.StatusBadRequest},
	} {
		t.Run(tt.name, func(t *testing.T) {
			page := httptest.NewRecorder()
			h.ServeHTTP(page, httptest.NewRequest("GET", "/setup", nil))
			form := testCookie(t, page, "sat_form")
			values := url.Values{
				"csrf": {form.Value}, "api_key": {testAPIKey}, "profile": {"76561198000000000"},
				"timezone": {"UTC"}, "password": {testPassword}, "confirm": {testPassword},
			}
			values.Set(tt.field, tt.value)
			w := httptest.NewRecorder()
			h.ServeHTTP(w, testFormRequest("/setup", values, form))
			if w.Code != tt.code || !strings.Contains(w.Body.String(), tt.message) || a.configured() {
				t.Fatalf("Invalid setup was not rejected: %d %s", w.Code, w.Body.String())
			}
			if _, err := os.Stat(filepath.Join(a.dir, "config.json")); !os.IsNotExist(err) {
				t.Fatal("Invalid setup persisted a configuration", err)
			}
		})
	}
}

func TestSettingsPasswordChange(t *testing.T) {
	dir := t.TempDir()
	original := credentialFixture(t, dir, false)
	a, err := newApp(context.Background(), dir, newSteamClient())
	if err != nil {
		t.Fatal(err)
	}
	a.sessions["test"] = Session{CSRF: "csrf", Expires: time.Now().Add(time.Hour)}
	a.sessions["other"] = Session{CSRF: "other-csrf", Expires: time.Now().Add(time.Hour)}
	oldSession := &http.Cookie{Name: "sat_session", Value: "test"}
	h := a.router()
	const newPassword = "SAT-new-password-2026"
	form := url.Values{"csrf": {"csrf"}, "timezone": {"UTC"}, "current_password": {testPassword}, "password": {newPassword}, "confirm": {"Mismatch"}}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, testFormRequest("/settings", form, oldSession))
	if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "Use matching passwords") || a.config.PasswordHash != original.PasswordHash || len(a.sessions) != 2 {
		t.Fatal("Mismatched password change modified credentials or sessions", w.Code)
	}
	form.Set("confirm", newPassword)
	w = httptest.NewRecorder()
	h.ServeHTTP(w, testFormRequest("/settings", form, oldSession))
	if w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/" {
		t.Fatal("Password change failed", w.Code)
	}
	current := testCookie(t, w, "sat_session")
	if _, ok := a.sessions[current.Value]; !ok || len(a.sessions) != 1 {
		t.Fatal("Password change did not replace previous sessions")
	}
	c, _, err := loadConfig(dir)
	if err != nil || c.APIKey != original.APIKey || c.EncryptedAPIKey != original.EncryptedAPIKey || !verifyPassword(c, newPassword) || verifyPassword(c, testPassword) {
		t.Fatal("Password change was not persisted or modified Steam credentials", err)
	}
	for _, old := range []string{"test", "other"} {
		req := httptest.NewRequest("GET", "/", nil)
		req.AddCookie(&http.Cookie{Name: "sat_session", Value: old})
		w = httptest.NewRecorder()
		h.ServeHTTP(w, req)
		if w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/login" {
			t.Fatal("Old session remained valid", old)
		}
	}
}
