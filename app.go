package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"time"
)

type App struct {
	dir    string
	mu     sync.Mutex
	config *Config
	db     Database
	ctx    context.Context
}

func newApp(ctx context.Context, dir string) (*App, error) {
	if e := os.MkdirAll(filepath.Join(dir, "icons"), 0700); e != nil {
		return nil, e
	}
	if e := os.Chmod(dir, 0700); e != nil {
		return nil, e
	}
	a := &App{dir: dir, db: Database{Version: 1, Games: map[string]Game{}}, ctx: ctx}
	var c Config
	if e := readJSON(filepath.Join(dir, "config.json"), &c); e == nil {
		if c.Version != 1 || !validSteamID(c.SteamID) || c.APIKey == "" || !validHex(c.PasswordHash, 64) || !validHex(c.PasswordSalt, 64) {
			return nil, errors.New("Invalid SAT configuration")
		}
		if _, e := time.LoadLocation(c.TimeZone); e != nil {
			return nil, errors.New("Invalid configured time zone")
		}
		a.config = &c
	} else if !errors.Is(e, os.ErrNotExist) {
		return nil, e
	}
	if e := readJSON(filepath.Join(dir, "games.json"), &a.db); e != nil && !errors.Is(e, os.ErrNotExist) {
		return nil, fmt.Errorf("Database could not be loaded: %w", e)
	}
	if a.db.Version != 1 {
		return nil, errors.New("Unsupported games.json schema")
	}
	if a.db.Games == nil {
		a.db.Games = map[string]Game{}
	}
	return a, nil
}

func (a *App) saveLocked() error { return writeJSON(filepath.Join(a.dir, "games.json"), a.db, true) }
func (a *App) configured() bool  { a.mu.Lock(); defer a.mu.Unlock(); return a.config != nil }

func (a *App) router() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain")
		_, _ = w.Write([]byte("ok\n"))
	})

	return mux
}
