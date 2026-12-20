package main

import (
	"context"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"io/fs"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

//go:embed web/*.html web/css/* web/js/* web/img/* web/timezones.json
var webFS embed.FS

type SyncState struct {
	Update              UpdateInfo `json:"update"`
	Running             bool       `json:"running"`
	Done                int        `json:"done"`
	Total               int        `json:"total"`
	Errors              int        `json:"errors"`
	Message             string     `json:"message"`
	LastSync            string     `json:"last_sync"`
	FullSummary         string     `json:"full_summary"`
	Initial             bool       `json:"initial"`
	Individual          bool       `json:"individual"`
	Warning             bool       `json:"warning"`
	WithAchievements    int        `json:"with_achievements"`
	NoAchievements      int        `json:"no_achievements"`
	PersonalUnavailable int        `json:"personal_unavailable"`
	SupportUnknown      int        `json:"support_unknown"`
	ZeroUnlocks         int        `json:"zero_unlocks"`
	ArtworkRevision     uint64     `json:"artwork_revision"`
	ArtworkPending      int        `json:"artwork_pending"`
	NextSync            string     `json:"next_sync"`
}

func (s SyncState) ProgressText() string {
	if !s.Running {
		return ""
	}
	if s.Total <= 0 {
		return "Preparing…"
	}
	return fmt.Sprintf("%d / %d (%d%%)", s.Done, s.Total, 100*s.Done/s.Total)
}

type App struct {
	update          UpdateInfo
	pending         map[string]bool
	iconPending     map[string]bool
	iconSlots       chan struct{}
	dir             string
	mu              sync.Mutex
	config          *Config
	db              Database
	ctx             context.Context
	sessions        map[string]Session
	loginWindow     time.Time
	loginAttempts   int
	setupMu         sync.Mutex
	steam           *SteamClient
	templates       *template.Template
	syncState       SyncState
	artworkRevision uint64
	profileMu       sync.Mutex
	scheduleWake    chan struct{}
	syncRetryAt     time.Time
}

func newApp(ctx context.Context, dir string, steam *SteamClient) (*App, error) {
	if e := prepareDataDir(dir); e != nil {
		return nil, e
	}
	a := &App{dir: dir, db: Database{Version: databaseSchema, Games: map[string]Game{}}, steam: steam, sessions: map[string]Session{}, ctx: ctx, pending: map[string]bool{}, iconPending: map[string]bool{}, iconSlots: make(chan struct{}, 3), scheduleWake: make(chan struct{}, 1)}
	c, migrateConfig, err := loadConfig(dir)
	if err == nil {
		if _, e := time.LoadLocation(c.TimeZone); e != nil {
			return nil, errors.New("Invalid configured time zone")
		}
		if c.SyncInterval == nil || !validSyncInterval(*c.SyncInterval) {
			hours := defaultSyncInterval
			c.SyncInterval = &hours
			migrateConfig = true
		}
		a.config = &c
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	legacy := struct {
		Database
		ProfileName string `json:"profile_name,omitempty"`
	}{Database: a.db}
	dbExists := true
	if e := readJSON(filepath.Join(dir, "games.json"), &legacy); e != nil {
		if !errors.Is(e, os.ErrNotExist) {
			return nil, fmt.Errorf("Database could not be loaded: %w", e)
		}
		dbExists = false
	}
	a.db = legacy.Database
	if a.db.Version != 1 && a.db.Version != databaseSchema {
		return nil, errors.New("Unsupported games.json schema")
	}
	migrateDB := a.db.Version != databaseSchema
	a.db.Version = databaseSchema
	if a.db.Games == nil {
		a.db.Games = map[string]Game{}
	}
	if a.config != nil && legacy.ProfileName != "" && c.SteamName != legacy.ProfileName {
		c.SteamName = legacy.ProfileName
		migrateConfig = true
	}
	if a.config != nil && migrateConfig {
		if c.APIKey != "" {
			if err := saveConfig(dir, &c, c.Version == 1); err != nil {
				return nil, fmt.Errorf("Could not migrate configuration: %w", err)
			}
		} else {
			if err := writeJSON(filepath.Join(dir, "config.json"), c, false); err != nil {
				return nil, err
			}
		}
		a.config = &c
	}
	for id, g := range a.db.Games {
		g.normalize()
		if validAppID(id) {
			path := filepath.Join(dir, "icons", id+".jpg")
			if _, err := os.Stat(path); err == nil && !validCachedIcon(path) {
				_ = os.Remove(path)
				g.IconAttempt, g.IconError = "", ""
			}
			if !validCachedIcon(path) && g.IconError == "" {
				g.IconAttempt = ""
			}
		}
		a.db.Games[id] = g
	}
	a.db.LastSummary = shortSyncMessage(a.db.LastSummary)
	if dbExists && migrateDB {
		if err := a.saveLocked(); err != nil {
			return nil, fmt.Errorf("Could not migrate database: %w", err)
		}
	}
	cleanupData(dir, a.db.Games, dbExists)
	a.syncState.LastSync = a.db.LastSync
	a.syncState.FullSummary = a.db.LastSummary
	a.syncState.Message = a.db.LastSummary
	a.syncState.Warning = strings.Contains(a.db.LastSummary, "warnings") || strings.Contains(a.db.LastSummary, "failed") || strings.Contains(a.db.LastSummary, "paused")
	if a.config != nil && a.config.APIKey == "" {
		a.syncState.Message = credentialNotice
		a.syncState.Warning = true
	}
	a.templates = template.Must(template.ParseFS(webFS, "web/*.html"))
	return a, nil
}

func (a *App) saveLocked() error {
	for id, g := range a.db.Games {
		g.normalize()
		a.db.Games[id] = g
	}
	return writeJSON(filepath.Join(a.dir, "games.json"), a.db, true)
}

func (a *App) configured() bool { a.mu.Lock(); defer a.mu.Unlock(); return a.config != nil }

func (a *App) router() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain")
		_, _ = w.Write([]byte("ok\n"))
	})
	for _, dir := range []string{"css", "js", "img"} {
		static, err := fs.Sub(webFS, "web/"+dir)
		if err != nil {
			panic(err)
		}
		prefix := "/" + dir + "/"
		mux.Handle("GET "+prefix, http.StripPrefix(prefix, http.FileServer(http.FS(static))))
	}
	mux.HandleFunc("GET /timezones.json", func(w http.ResponseWriter, r *http.Request) {
		data, err := webFS.ReadFile("web/timezones.json")
		if err != nil {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(data)
	})
	mux.HandleFunc("GET /setup", a.setupPage)
	mux.HandleFunc("POST /setup", a.setupSubmit)
	mux.HandleFunc("GET /login", a.loginPage)
	mux.HandleFunc("POST /login", a.loginSubmit)
	mux.HandleFunc("GET /{$}", a.auth(a.dashboard))
	mux.HandleFunc("GET /settings", a.auth(a.settingsPage))
	mux.HandleFunc("POST /settings", a.auth(a.settingsSubmit))
	mux.HandleFunc("POST /logout", a.auth(a.logout))
	mux.HandleFunc("GET /api/sync", a.auth(a.syncAPI))
	mux.HandleFunc("POST /sync", a.auth(a.refresh))
	mux.HandleFunc("POST /track", a.auth(a.track))
	mux.HandleFunc("GET /icons/{file}", a.auth(a.serveIcon))
	mux.HandleFunc("GET /avatar.jpg", a.auth(a.serveAvatar))
	mux.HandleFunc("POST /refresh-icon", a.auth(a.refreshIcon))
	mux.HandleFunc("GET /export", a.auth(a.export))
	mux.HandleFunc("POST /diagnostics", a.auth(a.diagnostics))
	mux.HandleFunc("POST /hide", a.auth(a.hide))
	mux.HandleFunc("POST /rename", a.auth(a.renameGame))
	mux.HandleFunc("POST /import", a.auth(a.importGames))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("Content-Security-Policy", "default-src 'self'; img-src 'self' data:; style-src 'self'; script-src 'self'; object-src 'none'; base-uri 'none'; frame-ancestors 'none'; form-action 'self'")
		if strings.HasPrefix(r.URL.Path, "/css/") || strings.HasPrefix(r.URL.Path, "/js/") || strings.HasPrefix(r.URL.Path, "/img/") || r.URL.Path == "/timezones.json" {
			w.Header().Set("Cache-Control", "no-cache")
		} else {
			w.Header().Set("Cache-Control", "no-store")
		}
		mux.ServeHTTP(w, r)
	})
}

func (a *App) auth(next func(http.ResponseWriter, *http.Request, Session)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !a.configured() {
			http.Redirect(w, r, "/setup", 303)
			return
		}
		s, ok := a.session(r)
		if !ok {
			http.Redirect(w, r, "/login", 303)
			return
		}
		if r.Method == "POST" {
			r.Body = http.MaxBytesReader(w, r.Body, 12<<20)
			var e error
			if strings.HasPrefix(r.Header.Get("Content-Type"), "multipart/form-data") {
				e = r.ParseMultipartForm(1 << 20)
				if r.MultipartForm != nil {
					defer r.MultipartForm.RemoveAll()
				}
			} else {
				e = r.ParseForm()
			}
			if e != nil {
				http.Error(w, "Invalid or oversized request", 400)
				return
			}
			if s.CSRF != r.FormValue("csrf") {
				http.Error(w, "Invalid form token", 403)
				return
			}
		}
		next(w, r, s)
	}
}

func (a *App) render(w http.ResponseWriter, name string, data any) {
	a.mu.Lock()
	update := a.update
	profileName := ""
	keyRequired := false
	interval := defaultSyncInterval
	lastSync, nextSync := "", ""
	if a.config != nil {
		profileName = a.config.SteamName
		keyRequired = a.config.APIKey == ""
		interval = a.config.intervalHours()
		tz, err := time.LoadLocation(a.config.TimeZone)
		if err != nil {
			tz = time.UTC
		}
		lastSync = displayTime(a.db.LastSync, tz)
		nextSync = a.nextSyncDisplayLocked(tz, time.Now())
	}
	a.mu.Unlock()
	switch page := data.(type) {
	case FormPage:
		page.Update = update
		page.SyncInterval = interval
		page.LastSync, page.NextSync = lastSync, nextSync
		if page.Settings {
			page.KeyRequired = keyRequired
			if profileName != "" {
				page.SteamName = profileName
			}
		}
		data = page
	case Dashboard:
		page.Update = update
		data = page
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if e := a.templates.ExecuteTemplate(w, name, data); e != nil {
		log.Print("Render error: ", e)
	}
}

type FormPage struct {
	Update                                                    UpdateInfo
	Title, CSRF, Error, Profile, TimeZone, SteamName, SteamID string
	Setup, Settings, KeyRequired                              bool
	Version                                                   string
	Diagnostics                                               []Diagnostic
	TestID                                                    string
	SyncInterval                                              int
	LastSync, NextSync                                        string
}

func (a *App) setupPage(w http.ResponseWriter, r *http.Request) {
	if a.configured() {
		http.Redirect(w, r, "/", 303)
		return
	}
	a.render(w, "login", FormPage{Title: "Set up", CSRF: formToken(w, r), Setup: true, TimeZone: "", Version: version})
}

func (a *App) setupSubmit(w http.ResponseWriter, r *http.Request) {
	a.setupMu.Lock()
	defer a.setupMu.Unlock()
	if a.configured() {
		http.Redirect(w, r, "/", 303)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 32<<10)
	if e := r.ParseForm(); e != nil || !validFormToken(r) {
		http.Error(w, "Invalid setup form", 403)
		return
	}
	key := strings.TrimSpace(r.FormValue("api_key"))
	profile := strings.TrimSpace(r.FormValue("profile"))
	pw := r.FormValue("password")
	tz := strings.TrimSpace(r.FormValue("timezone"))
	fail := func(msg string) {
		csrf := formToken(w, r)
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.WriteHeader(400)
		a.render(w, "login", FormPage{Title: "Set up", CSRF: csrf, Setup: true, Error: msg, Profile: profile, TimeZone: tz, Version: version})
	}
	if !validHex(key, 32) {
		fail("Enter a valid 32-character Steam Web API key.")
		return
	}
	if len(pw) < 12 || len(pw) > 1024 {
		fail("Use a password of at least 12 characters.")
		return
	}
	if pw != r.FormValue("confirm") {
		fail("Passwords do not match.")
		return
	}
	if _, e := time.LoadLocation(tz); e != nil {
		fail("Use a valid time zone, for example Europe/Amsterdam.")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 90*time.Second)
	defer cancel()
	id, name, e := a.steam.resolve(ctx, key, profile)
	if e != nil {
		fail(e.Error())
		return
	}
	hours := defaultSyncInterval
	c := Config{Version: configSchema, SteamID: id, SteamName: name, APIKey: key, TimeZone: tz, SyncInterval: &hours}
	owned, e := a.steam.owned(ctx, c)
	if e != nil {
		fail(e.Error())
		return
	}
	setupWarning := ""
	best := -1
	var sample OwnedGame
	for _, o := range owned {
		if o.HasStats && o.Playtime > best {
			best = o.Playtime
			sample = o
		}
	}
	if sample.AppID > 0 {
		id := fmt.Sprint(sample.AppID)
		old := Game{HasStats: true, Tracked: true}
		if _, e := a.steam.achievementStats(ctx, c, id, old, nil); e != nil {
			setupWarning = "Steam personal achievement test failed: " + e.Error()
		}
	}
	setPassword(&c, pw)
	if e = saveConfig(a.dir, &c, true); e != nil {
		log.Print(e)
		fail("Unable to save configuration. Check data volume permissions.")
		return
	}
	a.mu.Lock()
	a.config = &c
	a.mu.Unlock()
	a.newSession(w, r)
	if setupWarning != "" {
		a.mu.Lock()
		a.syncState.Message = setupWarning
		a.syncState.Warning = true
		a.syncRetryAt = time.Now().Add(syncRetryDelay)
		a.mu.Unlock()
		a.wakeScheduler()
		http.Redirect(w, r, "/", 303)
		return
	}
	a.startSync("")
	a.wakeScheduler()
	http.Redirect(w, r, "/", 303)
}

func (a *App) loginPage(w http.ResponseWriter, r *http.Request) {
	if !a.configured() {
		http.Redirect(w, r, "/setup", 303)
		return
	}
	if _, ok := a.session(r); ok {
		http.Redirect(w, r, "/", 303)
		return
	}
	a.render(w, "login", FormPage{Title: "Sign in", CSRF: formToken(w, r), Version: version})
}

func (a *App) loginSubmit(w http.ResponseWriter, r *http.Request) {
	if !a.configured() {
		http.Redirect(w, r, "/setup", 303)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 32<<10)
	if e := r.ParseForm(); e != nil || !validFormToken(r) {
		http.Error(w, "Invalid form", 403)
		return
	}
	if !a.rateLimitLogin() {
		w.Header().Set("Retry-After", "60")
		http.Error(w, "Too many login attempts. Try again in a minute.", 429)
		return
	}
	a.mu.Lock()
	c := *a.config
	a.mu.Unlock()
	if !verifyPassword(c, r.FormValue("password")) {
		csrf := formToken(w, r)
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.WriteHeader(401)
		a.render(w, "login", FormPage{Title: "Sign in", Error: "Incorrect password.", CSRF: csrf, Version: version})
		return
	}
	a.newSession(w, r)
	http.Redirect(w, r, "/", 303)
}

func (a *App) logout(w http.ResponseWriter, r *http.Request, s Session) {
	if c, e := r.Cookie("sat_session"); e == nil {
		a.mu.Lock()
		delete(a.sessions, c.Value)
		a.mu.Unlock()
	}
	cookie(w, r, "sat_session", "", -1)
	http.Redirect(w, r, "/login", 303)
}

func (a *App) settingsPage(w http.ResponseWriter, r *http.Request, s Session) {
	a.mu.Lock()
	c := *a.config
	a.mu.Unlock()
	a.render(w, "login", FormPage{Title: "Settings", Settings: true, CSRF: s.CSRF, TimeZone: c.TimeZone, SteamName: c.SteamName, SteamID: c.SteamID, Version: version})
}

func (a *App) settingsSubmit(w http.ResponseWriter, r *http.Request, s Session) {
	a.setupMu.Lock()
	defer a.setupMu.Unlock()
	a.mu.Lock()
	c := *a.config
	a.mu.Unlock()
	fail := func(msg string) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.WriteHeader(400)
		a.render(w, "login", FormPage{Title: "Settings", Settings: true, CSRF: s.CSRF, Error: msg, TimeZone: c.TimeZone, SteamName: c.SteamName, SteamID: c.SteamID, Version: version})
	}
	if !a.rateLimitLogin() {
		http.Error(w, "Too many attempts. Try again in a minute.", 429)
		return
	}
	if !verifyPassword(c, r.FormValue("current_password")) {
		fail("Current password is incorrect.")
		return
	}
	tz := strings.TrimSpace(r.FormValue("timezone"))
	if _, e := time.LoadLocation(tz); e != nil {
		fail("Invalid time zone.")
		return
	}
	c.TimeZone = tz
	if raw := r.FormValue("sync_interval_hours"); raw != "" {
		hours, err := strconv.Atoi(raw)
		if err != nil || !validSyncInterval(hours) {
			fail("Invalid sync interval.")
			return
		}
		c.SyncInterval = &hours
	}
	key := strings.TrimSpace(r.FormValue("api_key"))
	if key != "" {
		if !validHex(key, 32) {
			fail("Invalid API key format.")
			return
		}
		c.APIKey = key
		if _, e := a.steam.owned(r.Context(), c); e != nil {
			fail(e.Error())
			return
		}
	}
	if c.APIKey == "" {
		fail("Enter a Steam Web API key to restore sync.")
		return
	}
	changed := false
	if pw := r.FormValue("password"); pw != "" {
		if len(pw) < 12 || len(pw) > 1024 || pw != r.FormValue("confirm") {
			fail("Use matching passwords of at least 12 characters.")
			return
		}
		setPassword(&c, pw)
		changed = true
	}
	a.mu.Lock()
	c.SteamName = a.config.SteamName
	recovering := a.config.APIKey == ""
	if e := saveConfig(a.dir, &c, key != ""); e != nil {
		a.mu.Unlock()
		fail("Could not save settings.")
		return
	}
	a.config = &c
	if recovering {
		a.syncState.Message = a.db.LastSummary
		a.syncState.Warning = strings.Contains(a.db.LastSummary, "warnings") || strings.Contains(a.db.LastSummary, "failed") || strings.Contains(a.db.LastSummary, "paused")
	}
	a.syncRetryAt = time.Time{}
	if changed {
		a.sessions = map[string]Session{}
	}
	a.mu.Unlock()
	if changed {
		a.newSession(w, r)
	}
	a.wakeScheduler()
	http.Redirect(w, r, "/", 303)
}

func (a *App) syncAPI(w http.ResponseWriter, r *http.Request, s Session) {
	a.mu.Lock()
	state := a.syncState
	state.ArtworkRevision = a.artworkRevision
	state.ArtworkPending = len(a.iconPending)
	tz, err := time.LoadLocation(a.config.TimeZone)
	if err != nil {
		tz = time.UTC
	}
	state.LastSync = displayTime(a.db.LastSync, tz)
	state.NextSync = a.nextSyncDisplayLocked(tz, time.Now())
	state.Update = a.update
	a.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(struct {
		SyncState
		ProgressText string `json:"progress_text"`
	}{
		SyncState:    state,
		ProgressText: state.ProgressText(),
	})
}

func (a *App) refresh(w http.ResponseWriter, r *http.Request, s Session) {
	id := strings.TrimSpace(r.FormValue("id"))
	if id != "" && !validAppID(id) {
		http.Error(w, "Invalid App ID", 400)
		return
	}
	if !a.startSync(id) {
		a.mu.Lock()
		missing := a.config != nil && a.config.APIKey == ""
		a.mu.Unlock()
		if missing {
			http.Redirect(w, r, "/settings", 303)
			return
		}
		http.Redirect(w, r, "/?message=Sync+already+running", 303)
		return
	}
	http.Redirect(w, r, "/", 303)
}

func (a *App) track(w http.ResponseWriter, r *http.Request, s Session) {
	id := strings.TrimSpace(r.FormValue("id"))
	if !validAppID(id) {
		http.Error(w, "Invalid Steam App ID", 400)
		return
	}
	a.mu.Lock()
	g := a.db.Games[id]
	if g.Name == "" {
		g.Name = "App " + id
	}
	g.Tracked = true
	if g.Discovery == "" {
		g.Discovery = "manual"
	}
	if g.Hidden {
		a.mu.Unlock()
		http.Redirect(w, r, "/?message=Game+is+hidden.+Unhide+it+from+the+Hidden+tab.", 303)
		return
	}
	if name := strings.TrimSpace(r.FormValue("name")); name != "" {
		if len([]rune(name)) > 250 {
			a.mu.Unlock()
			http.Error(w, "Game name is too long", 400)
			return
		}
		g.Name = name
		g.NameOverride = true
	}
	a.db.Games[id] = g
	e := a.saveLocked()
	a.mu.Unlock()
	if e != nil {
		http.Error(w, "Could not save tracking list", 500)
		return
	}
	a.queueIcon(id, true)
	a.startSync(id)
	http.Redirect(w, r, "/", 303)
}

type SetRow struct {
	AchievementSet
	Date string
}

type GameRow struct {
	Game
	SortDate                                        string
	SetRows                                         []SetRow
	ID, Date, StatusLabel, StatusClass, SteamStatus string
	Percentage                                      int
	HasIcon                                         bool
	SteamStatusClass, CompletedSets                 string
}

type SuggestionGroup struct {
	Title string
	Rows  []GameRow
}

type Dashboard struct {
	Update                                               UpdateInfo
	HiddenRows, AllRows                                  []GameRow
	HiddenCount                                          int
	SuggestionGroups                                     []SuggestionGroup
	CSRF, SteamID, SteamName, Version, LastSync, Message string
	Rows, Suggestions                                    []GameRow
	Years                                                []YearStat
	Undated, YearGames, YearExtraSets                    int
	Completed, Recomplete, InProgress, Unknown           int
	Sync                                                 SyncState
	AvatarHash                                           string
	HasAvatar                                            bool
	NextSync                                             string
}

func (a *App) dashboard(w http.ResponseWriter, r *http.Request, s Session) {
	a.mu.Lock()
	c := *a.config
	db := Database{Version: databaseSchema, Games: map[string]Game{}, LastSync: a.db.LastSync, AccountCreated: a.db.AccountCreated, AvatarHash: a.db.AvatarHash}
	for id, g := range a.db.Games {
		db.Games[id] = g
	}
	state := a.syncState
	state.ArtworkRevision = a.artworkRevision
	state.ArtworkPending = len(a.iconPending)
	tz, e := time.LoadLocation(c.TimeZone)
	if e != nil {
		tz = time.UTC
	}
	nextSync := a.nextSyncDisplayLocked(tz, time.Now())
	a.mu.Unlock()
	d := Dashboard{CSRF: s.CSRF, SteamID: c.SteamID, SteamName: c.SteamName, Version: version, LastSync: displayTime(db.LastSync, tz), NextSync: nextSync, Sync: state, AvatarHash: db.AvatarHash, HasAvatar: validCachedIcon(filepath.Join(a.dir, "avatar.jpg")), Message: r.URL.Query().Get("message")}
	d.Years, d.Undated, d.YearGames, d.YearExtraSets = annualStatsWithYears(db, tz, time.Now())
	for id, g := range db.Games {
		status := g.Status()
		cl := "secondary"
		switch status {
		case "Completed":
			cl = "success"
		case "Recomplete":
			cl = "warning"
		case "In progress":
			cl = "primary"
		}
		steamStatus, steamClass := "Unknown", "unknown"
		official, completedSets := g.OfficialStatus()
		if official != nil {
			if *official {
				steamStatus, steamClass = "Completed", "complete"
			} else {
				steamStatus, steamClass = "Incomplete", "incomplete"
			}
		}
		if len(g.Sets) < 2 {
			completedSets = ""
		}
		row := GameRow{Game: g, ID: id, Date: displayDate(g.LastAchievement, tz), SortDate: formatDate(g.LastAchievement, tz), StatusLabel: status, StatusClass: cl, SteamStatus: steamStatus, SteamStatusClass: steamClass, CompletedSets: completedSets, Percentage: g.Percent(), HasIcon: validAppID(id) && validCachedIcon(filepath.Join(a.dir, "icons", id+".jpg"))}
		for _, set := range g.Sets {
			row.SetRows = append(row.SetRows, SetRow{set, displayDate(set.LastCompleted, tz)})
		}
		if g.Hidden {
			d.HiddenRows = append(d.HiddenRows, row)
			d.HiddenCount++
			continue
		}
		if g.Tracked {
			d.Rows = append(d.Rows, row)
			switch status {
			case "Completed":
				d.Completed++
			case "Recomplete":
				d.Recomplete++
			case "In progress":
				d.InProgress++
			default:
				d.Unknown++
			}
		} else if g.HasTotal() && g.GameTotal > 0 {
			d.Suggestions = append(d.Suggestions, row)
		}
	}
	sort.Slice(d.Rows, func(i, j int) bool { return strings.ToLower(d.Rows[i].Name) < strings.ToLower(d.Rows[j].Name) })
	sort.Slice(d.Suggestions, func(i, j int) bool {
		x, y := d.Suggestions[i], d.Suggestions[j]
		if x.Known != y.Known {
			return x.Known
		}
		if x.Known && y.Known {
			a, b := int64(x.MyTotal)*int64(y.GameTotal), int64(y.MyTotal)*int64(x.GameTotal)
			if a != b {
				return a > b
			}
		}
		return strings.ToLower(d.Suggestions[i].Name) < strings.ToLower(d.Suggestions[j].Name)
	})
	sort.Slice(d.HiddenRows, func(i, j int) bool {
		return strings.ToLower(d.HiddenRows[i].Name) < strings.ToLower(d.HiddenRows[j].Name)
	})
	d.AllRows = append(append([]GameRow{}, d.Rows...), d.HiddenRows...)
	groups := []SuggestionGroup{{Title: "In progress"}, {Title: "Not started"}, {Title: "Achievement data unavailable"}}
	for _, row := range d.Suggestions {
		n := 0
		if !row.Known {
			n = 2
		} else if row.MyTotal == 0 {
			n = 1
		}
		groups[n].Rows = append(groups[n].Rows, row)
	}
	for _, g := range groups {
		if len(g.Rows) > 0 {
			d.SuggestionGroups = append(d.SuggestionGroups, g)
		}
	}
	a.render(w, "dashboard", d)
}

func (a *App) renameGame(w http.ResponseWriter, r *http.Request, s Session) {
	id := strings.TrimSpace(r.FormValue("id"))
	name := strings.TrimSpace(r.FormValue("name"))
	if !validAppID(id) || len([]rune(name)) > 250 {
		http.Error(w, "Invalid App ID or game name", 400)
		return
	}
	a.mu.Lock()
	g, exists := a.db.Games[id]
	if !exists {
		a.mu.Unlock()
		http.NotFound(w, r)
		return
	}
	if name == "" {
		g.NameOverride = false
		g.Name = "App " + id
	} else {
		g.Name = name
		g.NameOverride = true
	}
	a.db.Games[id] = g
	err := a.saveLocked()
	a.mu.Unlock()
	if err != nil {
		http.Error(w, "Could not save game name", 500)
		return
	}
	if name == "" {
		a.startSync(id)
	}
	view := ""
	if g.Hidden {
		view = "&view=hidden"
	}
	http.Redirect(w, r, "/?message=Game+name+saved"+view, 303)
}

func (a *App) hide(w http.ResponseWriter, r *http.Request, s Session) {
	id := strings.TrimSpace(r.FormValue("id"))
	if !validAppID(id) {
		http.Error(w, "Invalid App ID", 400)
		return
	}
	a.mu.Lock()
	g, ok := a.db.Games[id]
	if !ok || !g.Tracked {
		a.mu.Unlock()
		http.NotFound(w, r)
		return
	}
	g.Hidden = r.FormValue("action") != "unhide"
	a.db.Games[id] = g
	e := a.saveLocked()
	a.mu.Unlock()
	if e != nil {
		http.Error(w, "Could not save visibility", 500)
		return
	}
	if !g.Hidden {
		a.queueIcon(id, true)
		http.Redirect(w, r, "/?message=Game+restored", 303)
		return
	}
	http.Redirect(w, r, "/?view=hidden", 303)
}

func (a *App) serveIcon(w http.ResponseWriter, r *http.Request, s Session) {
	name := r.PathValue("file")
	if !strings.HasSuffix(name, ".jpg") || !validAppID(strings.TrimSuffix(name, ".jpg")) {
		http.NotFound(w, r)
		return
	}
	path := filepath.Join(a.dir, "icons", name)
	if !validCachedIcon(path) {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Cache-Control", "private, no-cache")
	http.ServeFile(w, r, path)
}

func (a *App) export(w http.ResponseWriter, r *http.Request, s Session) {
	a.mu.Lock()
	defer a.mu.Unlock()
	tz, e := time.LoadLocation(a.config.TimeZone)
	if e != nil {
		tz = time.UTC
	}
	w.Header().Set("Content-Type", "text/csv; charset=utf-8")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s"`, exportFilename(time.Now(), tz)))
	if e = exportCSV(w, a.db, tz); e != nil {
		log.Print("CSV export failed: ", e)
	}
}

func (a *App) importGames(w http.ResponseWriter, r *http.Request, s Session) {
	f, _, e := r.FormFile("csv")
	if e != nil {
		http.Error(w, "Choose a CSV file", 400)
		return
	}
	defer f.Close()
	rows, e := parseCSV(f)
	if e != nil {
		http.Error(w, e.Error(), 400)
		return
	}
	historical := r.FormValue("historical") == "1"
	a.mu.Lock()
	for _, row := range rows {
		g, exists := a.db.Games[row.ID]
		g.Tracked = true
		if !exists {
			g.Discovery = "CSV import"
		}
		if !g.NameOverride && (!exists || placeholderName(g.Name, row.ID)) && !placeholderName(row.Name, row.ID) {
			g.Name = row.Name
		}
		if g.Name == "" {
			g.Name = "App " + row.ID
		}
		if !g.Known && g.LastChecked == "" {
			if !g.HasUnlocked() && row.MyKnown {
				g.MyTotal = row.My
				g.UnlockedKnown = true
				g.LastAchievement = row.Date
			}
			if !g.HasTotal() && row.TotalKnown {
				g.GameTotal = row.Total
				g.TotalKnown = true
			}
			g.Known = row.Known && g.MyTotal == row.My && g.GameTotal == row.Total
		}
		if row.Known && row.Total > 0 && row.My == row.Total {
			g.EverCompleted = true
			if g.LastCompleted == "" {
				g.LastCompleted = row.Date
			}
		}
		if historical {
			g.EverCompleted = true
		}
		if g.Complete() {
			g.EverCompleted = true
			if g.LastCompleted == "" {
				g.LastCompleted = g.LastAchievement
			}
		}
		a.db.Games[row.ID] = g
	}
	e = a.saveLocked()
	a.mu.Unlock()
	if e != nil {
		http.Error(w, "Could not save imported data", 500)
		return
	}
	http.Redirect(w, r, fmt.Sprintf("/?message=Imported+%d+games", len(rows)), 303)
}

func (a *App) refreshIcon(w http.ResponseWriter, r *http.Request, s Session) {
	id := strings.TrimSpace(r.FormValue("id"))
	if !validAppID(id) {
		http.Error(w, "Invalid App ID", 400)
		return
	}
	a.mu.Lock()
	g, exists := a.db.Games[id]
	a.mu.Unlock()
	if !exists || !g.Tracked {
		http.NotFound(w, r)
		return
	}
	a.queueIconMode(id, true, true)
	view := ""
	if g.Hidden {
		view = "&view=hidden"
	}
	http.Redirect(w, r, "/?message=Icon+refresh+queued"+view, 303)
}

func (a *App) serveAvatar(w http.ResponseWriter, r *http.Request, s Session) {
	path := filepath.Join(a.dir, "avatar.jpg")
	if !validCachedIcon(path) {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Cache-Control", "private, no-cache")
	http.ServeFile(w, r, path)
}

type IntervalOption struct {
	Hours    int
	Label    string
	Selected bool
}

func (f FormPage) Intervals() []IntervalOption {
	out := []IntervalOption{}
	for _, hours := range []int{1, 2, 4, 8, 12, 24, 48, 0} {
		label := fmt.Sprintf("Every %d hours", hours)
		if hours == 1 {
			label = "Every hour"
		}
		if hours == defaultSyncInterval {
			label += " (default)"
		}
		if hours == 0 {
			label = "Disabled"
		}
		out = append(out, IntervalOption{hours, label, hours == f.SyncInterval})
	}
	return out
}

func (s SyncState) UnknownCount() int { return s.PersonalUnavailable + s.SupportUnknown }
