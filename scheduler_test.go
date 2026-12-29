package main

import (
	"context"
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
	go func() {
		a.schedule()
		close(done)
	}()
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

func TestSyncClockAtMidnight(t *testing.T) {
	tz, err := time.LoadLocation("Europe/Amsterdam")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, tz)
	tests := []struct {
		offset time.Duration
		want   string
	}{
		{-time.Second, "31/12/2025 23:59"},
		{0, "00:00"},
		{8*time.Hour + time.Second, "08:00"},
		{24 * time.Hour, "02/01/2026 00:00"},
	}
	for _, tt := range tests {
		if got := syncClock(now.Add(tt.offset).UTC(), now, tz); got != tt.want {
			t.Errorf("Offset %s gave %q, want %q", tt.offset, got, tt.want)
		}
	}
	a := App{config: &Config{APIKey: testAPIKey}, db: Database{LastSync: timestamp(now)}}
	var s SyncState
	a.syncLabelsLocked(&s, tz, now)
	if s.LastLabel != "00:00" || s.NextLabel != "08:00" {
		t.Fatal(s)
	}
}

func TestSyncIntervalOptions(t *testing.T) {
	for _, hours := range []int{0, 1, 2, 4, 8, 12, 24, 48, -1, 3, 72} {
		c := Config{SyncInterval: &hours}
		want := hours
		if hours < 0 || hours == 3 || hours == 72 {
			want = defaultSyncInterval
		}
		if c.intervalHours() != want {
			t.Errorf("Interval %d should resolve to %d hours", hours, want)
		}
		options := (FormPage{SyncInterval: c.intervalHours()}).Intervals()
		selected := 0
		for _, option := range options {
			if !validSyncInterval(option.Hours) || option.Label == "" {
				t.Errorf("Invalid option: %+v", option)
			}
			if option.Selected {
				selected++
				if option.Hours != want {
					t.Errorf("Selected %d hours, expected %d", option.Hours, want)
				}
			}
		}
		if selected != 1 {
			t.Errorf("Expected one selected interval, got %d", selected)
		}
	}
}
