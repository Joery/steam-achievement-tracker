package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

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

func TestQueueIndividualSync(t *testing.T) {
	a, err := newApp(context.Background(), t.TempDir(), newSteamClient())
	if err != nil {
		t.Fatal(err)
	}
	a.config = &Config{TimeZone: "UTC", APIKey: strings.Repeat("a", 32)}
	a.syncState.Running = true
	first := a.startSync("123")
	repeated := a.startSync("123")
	full := a.startSync("")
	if !first || !repeated || full || len(a.pending) != 1 || !a.pending["123"] {
		t.Fatal("Individual queue not deduplicated")
	}
}

func TestSyncProgressText(t *testing.T) {
	tests := []struct {
		state SyncState
		want  string
	}{
		{SyncState{}, ""},
		{SyncState{Running: true}, "Preparing…"},
		{SyncState{Running: true, SyncCounts: SyncCounts{Total: 1000}}, "0 / 1000 (0%)"},
		{SyncState{Running: true, SyncCounts: SyncCounts{Done: 500, Total: 1000}}, "500 / 1000 (50%)"},
		{SyncState{Running: true, SyncCounts: SyncCounts{Done: 1, Total: 3}}, "1 / 3 (33%)"},
		{SyncState{Running: true, SyncCounts: SyncCounts{Done: 1000, Total: 1000}}, "1000 / 1000 (100%)"},
		{SyncState{SyncCounts: SyncCounts{Done: 1000, Total: 1000}}, ""},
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
	a.syncState = SyncState{Running: true, SyncCounts: SyncCounts{Done: 500, Total: 1000}, Message: "Synchronizing"}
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
		if !strings.Contains(body, `id="sync-count">500 of 1,000 games</div>`) || !strings.Contains(body, `id="sync-percent">50%</strong>`) || !strings.Contains(body, `aria-controls="sync-details"`) || !strings.Contains(body, "</html>") {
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

func TestCompactSyncSummary(t *testing.T) {
	old := "Synchronization finished: 5 games · 2 with achievements (1 completed, 1 not started) · 1 without achievements · 1 personal data unavailable · 1 support unknown"
	want := "Sync finished: 5 games · 2 with achievements · 1 without achievements · 2 unknown"
	if got := shortSyncMessage(old); got != want {
		t.Fatalf("Got %q, want %q", got, want)
	}
	dir := t.TempDir()
	if err := writeJSON(filepath.Join(dir, "games.json"), Database{Version: 1, Games: map[string]Game{}, LastSummary: old}, false); err != nil {
		t.Fatal(err)
	}
	a, err := newApp(context.Background(), dir, newSteamClient())
	if err != nil {
		t.Fatal(err)
	}
	if a.db.LastSummary != want || a.syncState.Message != want || a.syncSnapshot().FullSummary != want {
		t.Fatal("Saved sync summary was not normalized")
	}
}

func TestLibrarySyncCounts(t *testing.T) {
	var counts SyncCounts
	counts.Total = 6
	counts.record("100", Game{Known: true, GameTotal: 57, MyTotal: 55}, false)
	counts.record("101", Game{Known: true, GameTotal: 57}, false)
	counts.record("102", Game{Known: true}, false)
	counts.record("103", Game{}, false)
	counts.record("104", Game{Known: true, Warning: "Partial data", GameTotal: 57}, false)
	counts.record("105", Game{Known: true, GameTotal: 57, MyTotal: 55, Warning: "Previous warning"}, true)
	if counts.Done != 6 || counts.Successful() != 3 || counts.NoAchievements != 1 || counts.ZeroUnlocks != 1 || counts.Warnings != 2 || counts.Errors != 1 {
		t.Fatalf("Unexpected outcome counts: %+v", counts)
	}
	dir := t.TempDir()
	a, err := newApp(context.Background(), dir, newSteamClient())
	if err != nil {
		t.Fatal(err)
	}
	a.syncState.SyncCounts = counts
	a.completeLibrarySyncLocked("2026-01-01T00:00:00Z")
	a.syncState = SyncState{Individual: true, Running: true}
	a.syncState.record("106", Game{}, true)
	if err := a.saveLocked(); err != nil {
		t.Fatal(err)
	}
	restored, err := newApp(context.Background(), dir, newSteamClient())
	if err != nil {
		t.Fatal(err)
	}
	got := restored.syncSnapshot()
	if got.LastCounts == nil || !reflect.DeepEqual(*got.LastCounts, counts) || got.LastSync != "2026-01-01T00:00:00Z" {
		t.Fatalf("Last full sync did not survive an individual refresh and restart: %+v", got)
	}
}

func TestSyncBannerStates(t *testing.T) {
	last := SyncCounts{Done: 1000, Total: 1000, WithAchievements: 900, NoAchievements: 100}
	state := SyncState{Running: true, LastCounts: &last}
	if b := state.Banner(); !b.Preparing || b.Percent != "" || b.Counts.Total != 0 {
		t.Fatal(b)
	}
	state.SyncCounts = SyncCounts{Done: 680, Total: 1000}
	if b := state.Banner(); b.Title != "Syncing library" || b.Percent != "68%" || b.Subtitle != "680 of 1,000 games" {
		t.Fatal(b)
	}
	state.Individual = true
	state.Message = "Syncing queued game Example"
	if b := state.Banner(); !b.Previous || !reflect.DeepEqual(b.Counts, last) || b.Title != state.Message || b.Percent != "" {
		t.Fatal(b)
	}
	state = SyncState{LastCounts: &last, Warning: true, Message: "Library sync failed"}
	if b := state.Banner(); !b.Previous || b.Tone != "warning" || b.Percent != "" {
		t.Fatal(b)
	}
}

func TestSyncBreakdown(t *testing.T) {
	state := SyncState{Running: true, SyncCounts: SyncCounts{Done: 680, Total: 1000, WithAchievements: 510, NoAchievements: 165, Warnings: 3, Errors: 2, PersonalUnavailable: 1, ZeroUnlocks: 120}}
	b := state.Banner()
	if b.Counts.Successful() != 675 || b.Counts.Warnings != 3 || b.Counts.Errors != 2 || b.UnlockNote != "120 not started" || len(b.Notes) != 3 {
		t.Fatal(b)
	}
	state.Running = false
	state.Message = state.completionMessage()
	if b := state.Banner(); b.Tone != "error" || b.Title != "Sync completed with errors" {
		t.Fatal(b)
	}
}

func TestWithoutAchievementsHint(t *testing.T) {
	tests := []struct {
		counts SyncCounts
		want   string
	}{
		{SyncCounts{NoAchievements: 5}, ""},
		{SyncCounts{NoAchievements: 5, Unreleased: 1}, "Includes 1 unreleased game"},
		{SyncCounts{NoAchievements: 5, Unavailable: 2}, "Includes 2 unavailable games"},
		{SyncCounts{NoAchievements: 5, Unreleased: 1, Unavailable: 1}, "Includes 1 unreleased game and 1 unavailable game"},
	}
	for _, tt := range tests {
		if got := (SyncState{SyncCounts: tt.counts}).Banner().WithoutHint; got != tt.want || tt.counts.Successful() != 5 {
			t.Fatalf("Unexpected breakdown %q for %+v", got, tt.counts)
		}
	}
}

func TestSyncIssueLinks(t *testing.T) {
	var counts SyncCounts
	for i, id := range []string{"66670", "9", "8", "7", "6", "5", "4", "3", "2"} {
		counts.record(id, Game{Name: "Test <game>"}, true)
		if i == 0 && counts.notes()[0].More != "" {
			t.Fatal("Unexpected overflow")
		}
	}
	note := counts.notes()[0]
	if len(note.Apps) != 7 || note.More != "and 2 others" || note.Apps[0].ID != "2" || note.Apps[6].ID != "8" {
		t.Fatal(note)
	}
	one := counts
	one.Errors--
	if one.notes()[0].More != "and 1 other" {
		t.Fatal(one.notes())
	}
	counts.Total = counts.Done
	a, err := newApp(context.Background(), t.TempDir(), newSteamClient())
	if err != nil {
		t.Fatal(err)
	}
	a.config = &Config{TimeZone: "UTC"}
	a.db.LastCounts = &counts
	w := httptest.NewRecorder()
	a.dashboard(w, httptest.NewRequest("GET", "/", nil), Session{})
	if strings.Count(w.Body.String(), `href="/settings?test_id=`) != 7 || !strings.Contains(w.Body.String(), `href="/settings?test_id=2#diagnostics" data-tooltip="Test &lt;game&gt;"`) {
		t.Fatal("Expected seven safe diagnostic links")
	}
	w = httptest.NewRecorder()
	a.settingsPage(w, httptest.NewRequest("GET", "/settings?test_id=2", nil), Session{})
	if !strings.Contains(w.Body.String(), `value="2" placeholder="e.g. 730"`) {
		t.Fatal("Test App ID was not filled in")
	}
}

func TestNotStartedCount(t *testing.T) {
	counts := SyncCounts{WithAchievements: 1165, ZeroUnlocks: 810, Total: 1165, Done: 1165}
	a, err := newApp(context.Background(), t.TempDir(), newSteamClient())
	if err != nil {
		t.Fatal(err)
	}
	a.config = &Config{TimeZone: "UTC"}
	a.db.LastCounts = &counts
	w := httptest.NewRecorder()
	a.dashboard(w, httptest.NewRequest("GET", "/", nil), Session{})
	if !strings.Contains(w.Body.String(), `id="sync-good">1,165</span>`) || !strings.Contains(w.Body.String(), `<small id="sync-zero">810 not started</small>`) || counts.Successful() != 1165 {
		t.Fatal("Expected a secondary count beside the main total")
	}
	counts.ZeroUnlocks = 0
	if counts.UnlockNote() != "" {
		t.Fatal("Expected empty note for zero games")
	}
}

func TestSyncNoteCounts(t *testing.T) {
	var counts SyncCounts
	for i := 1; i <= 10; i++ {
		counts.record(fmt.Sprint(i), Game{StoreMissing: true, Warning: "Steam listing unavailable, awaiting confirmation"}, false)
	}
	counts.record("20", Game{Known: true, Warning: "Partial definitions"}, false)
	counts.record("21", Game{Availability: unreleased}, false)
	counts.record("22", Game{Availability: appUnavailable, StoreMissing: true}, false)
	counts.record("23", Game{Known: true, GameTotal: 20}, true)
	for i := 30; i < 36; i++ {
		counts.record(fmt.Sprint(i), Game{}, true)
	}
	if counts.Done != 20 || counts.Warnings != 11 || counts.Errors != 7 || counts.NoAchievements != 2 || counts.Successful() != 2 {
		t.Fatalf("Unexpected outcome totals: %+v", counts)
	}
	data, err := json.Marshal(counts)
	if err != nil {
		t.Fatal(err)
	}
	var saved SyncCounts
	if err = json.Unmarshal(data, &saved); err != nil {
		t.Fatal(err)
	}
	want := []string{
		"Release pending for 1 game.",
		"Steam Store listing unavailable for 1 app.",
		"Awaiting a second Steam Store check for 10 apps.",
		"Incomplete achievement data for 1 game.",
		"Could not retrieve personal progress for 1 game.",
		"Could not verify achievements for 6 games.",
	}
	for _, state := range []SyncState{{Running: true, SyncCounts: counts}, {LastCounts: &saved}} {
		notes := state.Banner().Notes
		if len(notes) != len(want) {
			t.Fatalf("Expected %d notes, got %+v", len(want), notes)
		}
		for i, note := range notes {
			if note.Text != want[i] {
				t.Errorf("Got %q, want %q", note.Text, want[i])
			}
		}
		if len(notes[2].Apps) != 7 || notes[2].More != "and 3 others" || len(notes[3].Apps) != 1 || notes[3].Apps[0].ID != "20" {
			t.Fatal("Expected separate app lists and an accurate overflow count", notes)
		}
	}
}

func TestSavedSyncNotesBeforeStoreBreakdown(t *testing.T) {
	var saved SyncCounts
	if err := json.Unmarshal([]byte(`{"warnings":10,"errors":6,"warning_apps":[{"id":"211"}]}`), &saved); err != nil {
		t.Fatal(err)
	}
	notes := saved.notes()
	if len(notes) != 2 || notes[0].Text != "Incomplete achievement data for 10 games." || notes[0].Apps[0].ID != "211" || notes[1].Text != "Could not verify achievements for 6 games." {
		t.Fatal("Expected original warning and error totals", notes)
	}
	if len((SyncCounts{}).notes()) != 0 {
		t.Fatal("Expected no notes for zero counts")
	}
}

func TestLargeSyncNoteCounts(t *testing.T) {
	a, err := newApp(context.Background(), t.TempDir(), newSteamClient())
	if err != nil {
		t.Fatal(err)
	}
	a.config = &Config{TimeZone: "UTC"}
	a.db.LastCounts = &SyncCounts{Total: 1001, Done: 1001, Warnings: 1000, Errors: 1}
	w := httptest.NewRecorder()
	a.dashboard(w, httptest.NewRequest("GET", "/", nil), Session{})
	expectedNotes := []string{
		`data-count="1000" aria-label="Warnings"`,
		`id="sync-warnings" class="sync-warning">1,000</dd>`,
		"Incomplete achievement data for 1,000 games.",
		"Could not verify achievements for 1 game.",
	}
	for _, want := range expectedNotes {
		if !strings.Contains(w.Body.String(), want) {
			t.Errorf("Expected %q", want)
		}
	}
}

func TestFailedFullSyncSave(t *testing.T) {
	a, _, _ := newRouteTestApp(t)
	a.steam = fixtureSteamClient(map[string]string{"GetOwnedGames": `{"response":{"game_count":0}}`})
	if err := os.Mkdir(filepath.Join(a.dir, "games.json"), 0700); err != nil {
		t.Fatal(err)
	}
	last := timestamp(time.Now().Add(-time.Minute))
	counts := &SyncCounts{Total: 7}
	a.db.LastSync, a.db.LastCounts, a.db.LastSummary = last, counts, "Previous scan"
	start := time.Now()
	a.runSync(*a.config, "")
	if a.db.LastSync != last || a.db.LastCounts != counts || a.db.LastSummary != "Previous scan" || !a.syncState.Warning {
		t.Fatal("Failed checkpoint replaced the saved summary", a.db, a.syncState)
	}
	due, ok := a.nextScheduledLocked(time.Now())
	if !ok || due.Before(start.Add(syncRetryDelay)) || due.After(time.Now().Add(syncRetryDelay)) {
		t.Fatal("Missing retry after failed checkpoint", due)
	}
}

func TestShutdownWaitsForInterruptedSync(t *testing.T) {
	a, _, _ := newRouteTestApp(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	a.ctx = ctx
	const last = "2026-01-01T00:00:00Z"
	a.db.LastSync = last
	started := make(chan struct{})
	a.steam = &SteamClient{base: "https://example.test", client: &http.Client{Transport: testTransport(func(r *http.Request) (*http.Response, error) {
		switch {
		case strings.Contains(r.URL.Path, "/GetOwnedGames/"):
			return testResponse(r, http.StatusOK, []byte(`{"response":{"games":[{"appid":101,"name":"Example"}]}}`)), nil
		case strings.Contains(r.URL.Path, "/GetGameAchievements/"):
			close(started)
			<-r.Context().Done()
			return nil, r.Context().Err()
		default:
			return testResponse(r, http.StatusNotFound, nil), nil
		}
	})}}
	if !a.startSync("") {
		t.Fatal("Full sync did not start")
	}
	select {
	case <-started:
		cancel()
	case <-time.After(5 * time.Second):
		t.Fatal("Sync did not reach the achievement request")
	}
	deadline, stop := context.WithTimeout(context.Background(), 5*time.Second)
	defer stop()
	if err := a.shutdown(deadline, &http.Server{}); err != nil {
		t.Fatal(err)
	}
	var db Database
	if err := readJSON(filepath.Join(a.dir, "games.json"), &db); err != nil {
		t.Fatal(err)
	}
	if db.LastSync != last || db.LastSummary != "Sync interrupted" || db.Games["101"].Name != "Example" || db.Games["101"].Error != "" {
		t.Fatal("Shutdown lost the checkpoint or recorded a misleading result", db)
	}
}
