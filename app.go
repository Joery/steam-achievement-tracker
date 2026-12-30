package main

import (
	"context"
	"errors"
	"fmt"
	"html/template"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"time"
)

type App struct {
	update          UpdateInfo
	pending         map[string]bool
	iconPending     map[string]bool
	iconSlots       chan struct{}
	dir             string
	mu              sync.Mutex
	workers         sync.WaitGroup
	config          *Config
	db              Database
	ctx             context.Context
	sessions        map[string]Session
	loginLimit      requestLimit
	diagnosticLimit requestLimit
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
	dbPath := filepath.Join(dir, "games.json")
	raw, err := os.ReadFile(dbPath)
	dbExists := err == nil
	var legacy databaseFile
	if dbExists {
		legacy, err = decodeDatabase(raw)
		if err != nil {
			return nil, fmt.Errorf("Database could not be loaded: %w", err)
		}
		a.db = legacy.Database
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("Database could not be loaded: %w", err)
	}
	if a.config == nil && (len(a.db.Games) != 0 || legacy.ProfileName != "") {
		return nil, errors.New("Found game data without config.json. Restore the matching configuration and secret.key or start with an empty data directory")
	}
	if !dbExists || a.config == nil {
		if _, err := os.Stat(dbPath + ".bak"); err == nil {
			return nil, errors.New("Found games.json.bak with incomplete storage. Restore the matching data directory before starting")
		} else if !errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("Could not check the database backup: %w", err)
		}
	}
	migrateDB := a.db.Version != databaseSchema
	a.db.Version = databaseSchema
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
			if !validCachedIcon(path) {
				if _, err := os.Stat(path); err == nil {
					_ = os.Remove(path)
					g.IconError = ""
				}
				if g.IconError == "" {
					g.IconAttempt = ""
				}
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
	a.restoreSyncSummary()
	if a.config != nil && a.config.APIKey == "" {
		a.syncState.Message = credentialNotice
		a.syncState.Warning = true
	}
	a.templates = template.Must(template.New("sat").Funcs(template.FuncMap{"grouped": groupedNumber}).ParseFS(webFS, "web/*.html", "web/partials/*.html"))
	return a, nil
}

func (a *App) configured() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.config != nil
}

func (a *App) background(work func()) {
	a.workers.Add(1)
	go func() {
		defer a.workers.Done()
		work()
	}()
}

func (a *App) shutdown(ctx context.Context, srv *http.Server) error {
	if err := srv.Shutdown(ctx); err != nil {
		return err
	}
	done := make(chan struct{})
	go func() {
		a.workers.Wait()
		close(done)
	}()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
