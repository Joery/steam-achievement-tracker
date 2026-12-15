package main

import (
	"context"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestPersistence(t *testing.T) {
	p := filepath.Join(t.TempDir(), "games.json")
	d := Database{Version: 1, Games: map[string]Game{"123": {Name: "Original"}}}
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

func TestSetupAndAuthentication(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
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
	defer steam.Close()
	a, e := newApp(ctx, t.TempDir(), &SteamClient{base: steam.URL, client: steam.Client()})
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
	var fc *http.Cookie
	for _, c := range w.Result().Cookies() {
		if c.Name == "sat_form" {
			fc = c
		}
	}
	if fc == nil {
		t.Fatal("No form cookie")
	}
	v := url.Values{"csrf": {fc.Value}, "api_key": {strings.Repeat("a", 32)}, "profile": {"76561198000000000"}, "timezone": {"UTC"}, "password": {"test-password-123"}, "confirm": {"test-password-123"}}
	req := httptest.NewRequest("POST", "/setup", strings.NewReader(v.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.AddCookie(fc)
	w = httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != 303 {
		t.Fatal(w.Code, w.Body.String())
	}
	var sc *http.Cookie
	for _, c := range w.Result().Cookies() {
		if c.Name == "sat_session" {
			sc = c
		}
	}
	if sc == nil {
		t.Fatal("No session")
	}
	waitForTestSync(t, a)
	req = httptest.NewRequest("GET", "/settings", nil)
	req.AddCookie(sc)
	w = httptest.NewRecorder()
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

func TestLegacyPartialCounts(t *testing.T) {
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
	g, e := s.stats(context.Background(), Config{}, "123", Game{})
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
				fmt.Fprint(w, `{"playerstats":{"success":true,"achievements":[{"apiname":"a","achieved":1,"unlocktime":1704067200}]}}`)
			case 2:
				fmt.Fprint(w, `{"playerstats":{"success":true,"achievements":[{"apiname":"a","achieved":1,"unlocktime":1704067200},{"apiname":"b","achieved":1,"unlocktime":1767225600}]}}`)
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
	g, e := s.stats(ctx, c, "123", Game{})
	if e != nil || !g.Complete() || !g.Tracked || !g.EverCompleted || g.GameTotal != 1 || g.LastCompleted != "2024-01-01T00:00:00Z" {
		t.Fatalf("Initial: %+v %v", g, e)
	}
	stage.Store(1)
	g, e = s.stats(ctx, c, "123", g)
	if e != nil || g.Status() != "Recomplete" || g.GameTotal != 2 || g.MyTotal != 1 || g.LastCompleted != "2024-01-01T00:00:00Z" {
		t.Fatalf("Reopened: %+v %v", g, e)
	}
	stage.Store(2)
	g, e = s.stats(ctx, c, "123", g)
	if e != nil || !g.Complete() || g.LastCompleted != "2026-01-01T00:00:00Z" {
		t.Fatalf("Recompleted: %+v %v", g, e)
	}
	stage.Store(3)
	prior := g
	g, e = s.stats(ctx, c, "123", g)
	if e == nil || g.GameTotal != prior.GameTotal || g.MyTotal != prior.MyTotal {
		t.Fatalf("Failure not preserved: %+v %v", g, e)
	}
}

func TestHTTPSetupAndDashboard(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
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
	defer steam.Close()
	a, e := newApp(ctx, t.TempDir(), &SteamClient{base: steam.URL, client: steam.Client()})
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
	var fc *http.Cookie
	for _, c := range w.Result().Cookies() {
		if c.Name == "sat_form" {
			fc = c
		}
	}
	if fc == nil {
		t.Fatal("No form cookie")
	}
	v := url.Values{"csrf": {fc.Value}, "api_key": {strings.Repeat("a", 32)}, "profile": {"76561198000000000"}, "timezone": {"UTC"}, "password": {"test-password-123"}, "confirm": {"test-password-123"}}
	req := httptest.NewRequest("POST", "/setup", strings.NewReader(v.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.AddCookie(fc)
	w = httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != 303 {
		t.Fatal(w.Code, w.Body.String())
	}
	var sc *http.Cookie
	for _, c := range w.Result().Cookies() {
		if c.Name == "sat_session" {
			sc = c
		}
	}
	if sc == nil {
		t.Fatal("No session")
	}
	waitForTestSync(t, a)
	a.mu.Lock()
	a.db.Games["123"] = Game{Name: "Test Game", Tracked: true, Known: true, MyTotal: 5, GameTotal: 6, EverCompleted: true, LastAchievement: "2026-12-01", LastCompleted: "2025-01-01"}
	a.mu.Unlock()
	req = httptest.NewRequest("GET", "/", nil)
	req.AddCookie(sc)
	w = httptest.NewRecorder()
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
	db := Database{Games: map[string]Game{"1": {Tracked: true, EverCompleted: true, LastCompleted: "2026-01-01"}, "2": {Tracked: true, Sets: []AchievementSet{{ID: "base", Base: true, LastCompleted: "2024-01-01"}, {ID: "dlc", LastCompleted: "2026-02-01"}, {ID: "dlc", LastCompleted: "2026-02-01"}}}, "3": {Tracked: true, EverCompleted: true}}}
	years, unknown := annualStats(db, time.UTC)
	if len(years) != 2 || years[0] != (YearStat{2026, 1, 1}) || years[1] != (YearStat{2024, 1, 0}) || unknown != 1 {
		t.Fatalf("%+v / %d", years, unknown)
	}
}
