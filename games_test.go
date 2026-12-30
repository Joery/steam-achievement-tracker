package main

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestGameActionValidation(t *testing.T) {
	tests := []struct {
		name, path, id, title string
		status                int
	}{
		{"InvalidTrackID", "/track", "01", "", http.StatusBadRequest},
		{"LongTrackName", "/track", "101", strings.Repeat("é", 251), http.StatusBadRequest},
		{"InvalidRenameID", "/rename", "0", "New", http.StatusBadRequest},
		{"LongRename", "/rename", "101", strings.Repeat("é", 251), http.StatusBadRequest},
		{"MissingRename", "/rename", "102", "New", http.StatusNotFound},
		{"InvalidHideID", "/hide", "4294967296", "", http.StatusBadRequest},
		{"UntrackedHide", "/hide", "101", "", http.StatusNotFound},
		{"MissingHide", "/hide", "102", "", http.StatusNotFound},
		{"InvalidSyncID", "/sync", "-1", "", http.StatusBadRequest},
		{"InvalidDiagnosticsID", "/diagnostics", "0", "", http.StatusBadRequest},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			a, h, cookie := newRouteTestApp(t)
			a.db.Games["101"] = Game{Name: "Example"}
			req := testFormRequest(tt.path, url.Values{"csrf": {"csrf"}, "id": {tt.id}, "name": {tt.title}}, cookie)
			w := httptest.NewRecorder()
			h.ServeHTTP(w, req)
			if w.Code != tt.status {
				t.Fatalf("Expected %d, got %d", tt.status, w.Code)
			}
			g := a.db.Games["101"]
			if len(a.db.Games) != 1 || g.Name != "Example" || g.Tracked || g.Hidden || g.NameOverride || a.syncState.Running {
				t.Fatal("Rejected request modified the library or started a sync")
			}
		})
	}
}

func TestTrackRenameAndRestore(t *testing.T) {
	a, h, cookie := newRouteTestApp(t)
	a.syncState.Running = true
	post := func(path, name, action, location string) {
		t.Helper()
		req := testFormRequest(path, url.Values{"csrf": {"csrf"}, "id": {"101"}, "name": {name}, "action": {action}}, cookie)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		if w.Code != http.StatusSeeOther || w.Header().Get("Location") != location {
			t.Fatalf("Expected %s to redirect to %q, got %d %q", path, location, w.Code, w.Header().Get("Location"))
		}
	}
	title := strings.Repeat("é", 250)
	post("/track", title, "", "/")
	g := a.db.Games["101"]
	if !g.Tracked || g.Discovery != "manual" || !g.NameOverride || g.Name != title || !a.pending["101"] {
		t.Fatal("Manual tracking did not save the supplied name and queue a refresh")
	}
	post("/hide", "", "hide", "/?view=hidden")
	post("/track", "Ignored", "", "/?message=Game+is+hidden.+Unhide+it+from+the+Hidden+tab.")
	if g := a.db.Games["101"]; !g.Hidden || g.Name != title || len(a.db.Games) != 1 {
		t.Fatal("Tracking a hidden game replaced it")
	}
	delete(a.pending, "101")
	a.steam = fixtureSteamClient(map[string]string{"GetSchemaForGame": `{"game":{"gameName":"Steam title"}}`})
	post("/rename", " ", "", "/?message=Game+name+saved&view=hidden")
	var persisted Database
	if err := readJSON(filepath.Join(a.dir, "games.json"), &persisted); err != nil {
		t.Fatal(err)
	}
	g = persisted.Games["101"]
	if !g.Hidden || g.NameOverride || g.Name != "Steam title" || !a.pending["101"] {
		t.Fatal("Expected a restored Steam title, preserved visibility and a queued sync")
	}
	a.iconPending["101"] = true
	post("/hide", "", "unhide", "/?message=Game+restored")
	if g := a.db.Games["101"]; g.Hidden || !g.Tracked {
		t.Fatal("Restoring a hidden game should keep it tracked")
	}
}

func TestRefreshViewAndQueue(t *testing.T) {
	tests := []struct {
		name, view, id, location string
		hidden, missingKey       bool
	}{
		{"All", "all", "101", "/", false, false},
		{"Completed", "completed", "101", "/?view=completed", false, false},
		{"Recomplete", "recomplete", "101", "/?view=recomplete", false, false},
		{"InProgress", "in-progress", "101", "/?view=in-progress", false, false},
		{"Unknown", "unknown", "101", "/?view=unknown", false, false},
		{"Hidden", "hidden", "101", "/?view=hidden", true, false},
		{"HiddenFallback", "", "101", "/?view=hidden", true, false},
		{"InvalidView", "other", "101", "/", false, false},
		{"FullSyncBusy", "completed", "", "/?message=Sync+already+running&view=completed", false, false},
		{"MissingKey", "", "101", "/settings", false, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			a, h, cookie := newRouteTestApp(t)
			a.syncState.Running = true
			a.db.Games["101"] = Game{Tracked: true, Hidden: tt.hidden}
			a.iconPending["101"] = true
			if tt.missingKey {
				a.config.APIKey = ""
			}
			req := testFormRequest("/sync?view="+tt.view, url.Values{"csrf": {"csrf"}, "id": {tt.id}}, cookie)
			w := httptest.NewRecorder()
			h.ServeHTTP(w, req)
			if w.Code != http.StatusSeeOther || w.Header().Get("Location") != tt.location {
				t.Fatalf("Expected redirect to %q, got %d %q", tt.location, w.Code, w.Header().Get("Location"))
			}
			if a.pending["101"] != (tt.id != "" && !tt.missingKey) {
				t.Fatal("Unexpected individual sync queue")
			}
		})
	}
}

func TestFailedVisibilityChange(t *testing.T) {
	a, h, c := newRouteTestApp(t)
	a.db.Games["101"] = Game{Tracked: true, Name: "Visible"}
	if err := a.saveLocked(); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(a.dir, "games.json")
	if err := os.Mkdir(path+".bak", 0700); err != nil {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, testFormRequest("/hide", url.Values{"csrf": {"csrf"}, "id": {"101"}}, c))
	if w.Code != http.StatusInternalServerError || a.db.Games["101"].Hidden {
		t.Fatal("Failed hide changed the live record", w.Code)
	}
	if err := os.Remove(path + ".bak"); err != nil {
		t.Fatal(err)
	}
	if err := a.saveLocked(); err != nil {
		t.Fatal(err)
	}
	var db Database
	if err := readJSON(path, &db); err != nil || db.Games["101"].Name != "Visible" || db.Games["101"].Hidden {
		t.Fatal("Failed change leaked into the next save", err)
	}
}

func TestUnsuccessfulGameNameReset(t *testing.T) {
	for _, key := range []string{"", testAPIKey} {
		a, h, cookie := newRouteTestApp(t)
		a.config.APIKey = key
		if key != "" {
			a.steam = fixtureSteamClient(nil)
		}
		a.db.Games["101"] = Game{Name: "Custom title", NameOverride: true, Tracked: true, Hidden: true}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, testFormRequest("/rename", url.Values{"csrf": {"csrf"}, "id": {"101"}}, cookie))
		g := a.db.Games["101"]
		if w.Code != http.StatusSeeOther || !strings.Contains(w.Header().Get("Location"), "Name+unchanged") ||
			!strings.Contains(w.Header().Get("Location"), "view=hidden") || g.Name != "Custom title" || !g.NameOverride || a.syncState.Running {
			t.Fatal("Failed reset discarded an override or lost the hidden view", w.Code, g)
		}
	}
}
