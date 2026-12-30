package main

import (
	"bytes"
	"context"
	"mime"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"reflect"
	"regexp"
	"strings"
	"testing"
	"time"
)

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

func postImport(t *testing.T, a *App, csv string) *httptest.ResponseRecorder {
	t.Helper()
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
		return postImport(t, a, csv)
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
	invalidInputs := []string{
		"Game,App ID,My total,Game total,Last achievement\nA,123,1,1,2026-01-01\nA,123,1,1,2026-01-01\n",
		"Game,App ID,My total\nA,0123,1\n",
	}
	for _, input := range invalidInputs {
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

func TestCSVValidationAndFormulaProtection(t *testing.T) {
	header := "Game,App ID,My total,Game total,Last achievement\n"
	tests := []struct {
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
	}
	for _, tt := range tests {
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
	aliases := []string{
		"Game,App ID,My total,Game total,Last achievement",
		"Name,ID,My Total,Game Total,Date of Last Achievement",
		"Title,ID,My Achievements,Total Achievements,Date",
	}
	for _, alias := range aliases {
		rows, err := parseCSV(strings.NewReader(alias + "\nGame,101,1,2,2026-01-01T01:00:00+01:00\n"))
		if err != nil || len(rows) != 1 || rows[0].Date != "2026-01-01T00:00:00Z" {
			t.Errorf("CSV header compatibility failed for %q: %+v, %v", alias, rows, err)
		}
	}
}

func TestPartialImportMerges(t *testing.T) {
	a, _, _ := newRouteTestApp(t)
	post := func(rows string, status int) {
		t.Helper()
		w := postImport(t, a, "Game,App ID,My total,Game total,Last achievement\n"+rows)
		if w.Code != status {
			t.Fatal("Unexpected import result", w.Code, w.Body.String())
		}
	}
	post("First,101,5,,\nSecond,102,,2,\n", http.StatusSeeOther)
	post("Third,103,1,1,\nFirst,101,,3,\n", http.StatusBadRequest)
	if len(a.db.Games) != 2 || a.db.Games["101"].HasTotal() {
		t.Fatal("Invalid merged counts changed the library", a.db)
	}
	post("First,101,,5,\nSecond,102,2,,\n", http.StatusSeeOther)
	if !a.db.Games["101"].Complete() || !a.db.Games["102"].Complete() {
		t.Fatal("Complementary rows did not establish completion", a.db)
	}
	post("First,101,5,5,2026-01-01\n", http.StatusSeeOther)
	if g := a.db.Games["101"]; g.LastAchievement != "2026-01-01" || g.LastCompleted != g.LastAchievement {
		t.Fatal("Compatible date was discarded", g)
	}
}
