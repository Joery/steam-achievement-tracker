package main

import (
	"context"
	"errors"
	"fmt"
	"html/template"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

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

func (s SyncState) UnknownCount() int { return s.PersonalUnavailable + s.SupportUnknown }
