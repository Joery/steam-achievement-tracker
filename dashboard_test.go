package main

import (
	"context"
	"encoding/xml"
	"html"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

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
	if hi < 0 || lo <= hi || zero <= lo || unknown <= zero || !strings.Contains(body, `Data unavailable (<span class="suggestion-count">1</span>)`) || !strings.Contains(body, `In progress (<span class="suggestion-count">2</span>)`) {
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
	if err := exportCSV(&csv, db, time.UTC); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(csv.String(), "Hidden Test") {
		t.Fatal(csv.String())
	}
	req = httptest.NewRequest("GET", "/", nil)
	req.AddCookie(&http.Cookie{Name: "sat_session", Value: "test"})
	w = httptest.NewRecorder()
	h.ServeHTTP(w, req)
	body := w.Body.String()
	tz, err := time.LoadLocation(a.config.TimeZone)
	if err != nil {
		t.Fatal(err)
	}
	if w.Code != 200 || !strings.Contains(body, "</html>") || !strings.Contains(body, "Last sync "+syncClock(time.Date(2025, 12, 31, 23, 0, 0, 0, time.UTC), time.Now(), tz)) || !strings.Contains(body, `class="mono date-cell">01/01/2026</td>`) || !strings.Contains(body, `Hidden (<span class="filter-count">1</span>)`) || !strings.Contains(body, `data-hidden="true"`) || !strings.Contains(body, "Data unavailable") {
		t.Fatalf("Render check failed %d", w.Code)
	}
	if err := os.WriteFile(filepath.Join(dir, "icons", "101.jpg"), testJPEG(t, 32, 32), 0600); err != nil {
		t.Fatal(err)
	}
	req = httptest.NewRequest("POST", "/hide", strings.NewReader("csrf=csrf&id=101&action=unhide"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.AddCookie(&http.Cookie{Name: "sat_session", Value: "test"})
	w = httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != 303 || a.db.Games["101"].Hidden {
		t.Fatal(w.Code)
	}
}

func TestRenameGame(t *testing.T) {
	a, err := newApp(context.Background(), t.TempDir(), newSteamClient())
	if err != nil {
		t.Fatal(err)
	}
	a.config = &Config{SteamID: "76561198000000000", TimeZone: "UTC"}
	a.sessions["test"] = Session{CSRF: "csrf", Expires: time.Now().Add(time.Hour)}
	a.db.Games["5324440"] = Game{Name: "App 5324440", Tracked: true}
	h := a.router()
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
	expectedCounts := []string{
		`<span>Tracked games</span>`,
		`<strong>5</strong>`,
		`data-filter="all">All (<span class="filter-count">5</span>)</button>`,
		`data-filter="Completed">Completed (<span class="filter-count">2</span>)</button>`,
		`data-filter="Recomplete">Recomplete (<span class="filter-count">1</span>)</button>`,
		`data-filter="In progress">In progress (<span class="filter-count">1</span>)</button>`,
		`data-filter="Unknown">Unknown (<span class="filter-count">1</span>)</button>`,
		`data-filter="Hidden">Hidden (<span class="filter-count">1</span>)</button>`,
	}
	for _, want := range expectedCounts {
		if !strings.Contains(w.Body.String(), want) {
			t.Errorf("Missing filter count %s", want)
		}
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
	expectedContent := []string{
		`class="steam-complete">Completed`,
		`1/2 sets`,
		`class="steam-incomplete">Incomplete`,
		`Base game: 1/1 · 01/01/2025`,
		`class="empty-year"`,
		`>2024</th>`,
		`id="next-sync">Next sync `,
		`class="account-avatar"`,
		`<form method="post" action="/sync">`,
		`data-tooltip="Refresh"`,
		`</html>`,
	}
	for _, want := range expectedContent {
		if !strings.Contains(body, want) {
			t.Errorf("Missing %q", want)
		}
	}
	for _, unwanted := range []string{"0/1 set", "1/1 set", "1 achievement sets"} {
		if strings.Contains(body, unwanted) {
			t.Errorf("Redundant single-set label: %q", unwanted)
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
		head, _, ok := strings.Cut(w.Body.String(), "</head>")
		if !ok || strings.Count(head, `<meta name="format-detection" content="telephone=no">`) != 1 {
			t.Errorf("Expected telephone detection meta tag in the head of %s", path)
		}
		return w.Body.String()
	}
	setup := get("/setup", false)
	setupContent := []string{
		`<h1>Set up</h1>`,
		`Open Steam API`,
		"Don't use your Steam password.",
		`id="timezones"`,
	}
	for _, want := range setupContent {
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
	settingsContent := []string{
		`aria-label="Back to dashboard"`,
		"/img/bootstrap-icons.svg#arrow-left",
		`<h1 class="mb-0">Settings</h1>`,
		`id="test-connection-label">Test</span>`,
		`id="timezones"`,
	}
	for _, want := range settingsContent {
		if !strings.Contains(settings, want) {
			t.Errorf("Missing settings content: %q", want)
		}
	}
	notice := get("/?view=hidden&message=Game+name+saved+%3Ctest%3E", true)
	noticeContent := []string{
		`id="dashboard-message" role="status"`,
		`Game name saved &lt;test&gt;`,
		`id="dismiss-message" aria-label="Dismiss message"`,
	}
	for _, want := range noticeContent {
		if !strings.Contains(notice, want) {
			t.Errorf("Missing dashboard feedback: %q", want)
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
	if !strings.Contains(body, `data-tooltip="Icon &lt;unavailable&gt;"`) {
		t.Error("Icon error tooltip missing or unescaped")
	}
	if !strings.Contains(body, `data-tooltip="Steam-recognized game completion"`) {
		t.Error("Steam status tooltip missing")
	}
	if !strings.Contains(body, `data-tooltip="Refresh"`) {
		t.Error("Refresh tooltip missing")
	}
}

func TestSuggestionAvailability(t *testing.T) {
	a, err := newApp(context.Background(), t.TempDir(), newSteamClient())
	if err != nil {
		t.Fatal(err)
	}
	a.config = &Config{TimeZone: "UTC"}
	a.db.Games = map[string]Game{
		"101": {Name: "Unverified", Error: "Timeout"},
		"102": {Name: "No awards", Known: true},
		"103": {Name: "Partial", TotalKnown: true, GameTotal: 57},
		"104": {Name: "Hidden", Hidden: true},
		"105": {Name: "Tracked", Tracked: true},
		"106": {Name: "Uncertain", Known: true, Error: "Timeout"},
	}
	w := httptest.NewRecorder()
	a.dashboard(w, httptest.NewRequest("GET", "/", nil), Session{})
	body := w.Body.String()
	if strings.Count(body, `class="suggestion-group" open`) != 1 || strings.Count(body, `data-suggestion="`) != 6 || strings.Count(body, `class="suggestion-group"`) != 3 {
		t.Fatal("Expected three groups and one initially expanded section")
	}
	before, after, ok := strings.Cut(body, "No achievements")
	if !ok || !strings.Contains(before, `data-suggestion="Unverified 101"`) || !strings.Contains(before, `data-suggestion="Uncertain 106"`) || !strings.Contains(before, `name="id" value="103"`) || !strings.Contains(after, `data-suggestion="No awards 102"`) {
		t.Fatal("Incorrect availability grouping")
	}
	unavailable, tracked, found := strings.Cut(before, "Already tracked")
	if !found || !strings.Contains(unavailable, "Data unavailable") || !strings.Contains(tracked, `data-suggestion="Hidden 104"`) || !strings.Contains(tracked, `data-suggestion="Tracked 105"`) || strings.Count(tracked, `already tracked" disabled`) != 2 || strings.Contains(tracked, `action="/track"`) {
		t.Fatal("Expected disabled actions for tracked and hidden games before the No achievements section")
	}
	readonly, _, _ := strings.Cut(after, `class="drawer-section"`)
	if strings.Contains(readonly, `action="/track"`) {
		t.Fatal("Games without achievements must be read-only in suggestions")
	}
}

func TestSuggestionMetadata(t *testing.T) {
	a, err := newApp(context.Background(), t.TempDir(), newSteamClient())
	if err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name     string
		game     Game
		want     []string
		progress bool
	}{
		{"InProgress", Game{Known: true, MyTotal: 55, GameTotal: 57}, []string{"55 / 57", "96%", `stroke-dasharray="55 57"`, "2 achievements remaining", "#trophy"}, true},
		{"NotStarted", Game{Known: true, GameTotal: 1}, []string{"0 / 1", "0%", "1 achievement remaining"}, true},
		{"Unavailable", Game{TotalKnown: true, GameTotal: 57}, []string{"? / 57", "Personal achievement data unavailable"}, false},
		{"UnknownTotal", Game{}, []string{"Steam App ID"}, false},
		{"NoAchievements", Game{Known: true}, []string{"Steam App ID"}, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var out strings.Builder
			row := GameRow{Game: tt.game, ID: "2483190", Percentage: tt.game.Percent()}
			if err := a.templates.ExecuteTemplate(&out, "suggestion-meta", row); err != nil {
				t.Fatal(err)
			}
			body := out.String()
			for _, want := range append(tt.want, "2483190", "#steam") {
				if !strings.Contains(body, want) {
					t.Errorf("Missing suggestion detail %q", want)
				}
			}
			if strings.Contains(body, `class="suggestion-ring"`) != tt.progress {
				t.Fatal("Unexpected progress visibility")
			}
		})
	}
}

func TestEmbeddedAssetRoutes(t *testing.T) {
	a, err := newApp(context.Background(), t.TempDir(), newSteamClient())
	if err != nil {
		t.Fatal(err)
	}
	h := a.router()
	page := httptest.NewRecorder()
	h.ServeHTTP(page, httptest.NewRequest(http.MethodGet, "/setup", nil))
	if page.Code != http.StatusOK {
		t.Fatal("Setup page unavailable", page.Code)
	}
	head, _, ok := strings.Cut(page.Body.String(), "</head>")
	if !ok {
		t.Fatal("Missing page head")
	}
	assets := map[string]bool{
		"/img/favicon.svg":         true,
		"/img/bootstrap-icons.svg": true,
		"/timezones.json":          true,
		"/css/tooltips.css":        true,
		"/js/tooltips.js":          true,
		"/js/suggestions.js":       true,
	}
	for _, pattern := range []string{"web/css/*.css", "web/js/*.js"} {
		files, err := fs.Glob(webFS, pattern)
		if err != nil || len(files) == 0 {
			t.Fatalf("Expected embedded files matching %s, got %v", pattern, err)
		}
		for _, file := range files {
			assets[strings.TrimPrefix(file, "web")] = true
		}
	}
	for _, match := range regexp.MustCompile(`(?:href|src)="(/[^"]+)"`).FindAllStringSubmatch(head, -1) {
		assets[match[1]] = true
	}
	for path := range assets {
		if path != "/timezones.json" && path != "/img/bootstrap-icons.svg" && strings.Count(head, `"`+path+`"`) != 1 {
			t.Errorf("Expected one reference to %s in the shared head", path)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))
		if w.Code != http.StatusOK || w.Body.Len() == 0 || w.Header().Get("Cache-Control") != "no-cache" {
			t.Errorf("Asset missing or incorrectly cached: %s (%d)", path, w.Code)
		}
	}
}
