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
