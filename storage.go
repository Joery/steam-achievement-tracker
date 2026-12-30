package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
)

type databaseFile struct {
	Database
	ProfileName string `json:"profile_name,omitempty"`
}

func decodeDatabase(data []byte) (databaseFile, error) {
	var file databaseFile
	var disk struct {
		*databaseFile
		Games map[string]*Game `json:"games"`
	}
	disk.databaseFile = &file
	if err := json.Unmarshal(data, &disk); err != nil {
		return file, fmt.Errorf("Invalid JSON in games.json: %w", err)
	}
	if file.Version != 1 && file.Version != databaseSchema {
		return file, errors.New("Unsupported or missing games.json schema")
	}
	if disk.Games == nil {
		return file, errors.New("Missing games object in games.json")
	}
	file.Games = make(map[string]Game, len(disk.Games))
	for id, g := range disk.Games {
		if !validAppID(id) || g == nil {
			return file, fmt.Errorf("Invalid game record in games.json for App ID %q", id)
		}
		file.Games[id] = *g
	}
	return file, nil
}

func readJSON(path string, value any) error {
	b, e := os.ReadFile(path)
	if e != nil {
		return e
	}
	if e = json.Unmarshal(b, value); e != nil {
		return fmt.Errorf("Invalid JSON in %s: %w", filepath.Base(path), e)
	}
	return nil
}

func atomicWrite(path string, b []byte) error {
	dir := filepath.Dir(path)
	f, e := os.CreateTemp(dir, ".sat-*")
	if e != nil {
		return e
	}
	defer os.Remove(f.Name())
	if e = f.Chmod(0600); e == nil {
		_, e = f.Write(b)
	}
	if e == nil {
		e = f.Sync()
	}
	ce := f.Close()
	if e == nil {
		e = ce
	}
	if e != nil {
		return e
	}
	if e = os.Rename(f.Name(), path); e != nil {
		return e
	}
	if d, e := os.Open(dir); e == nil {
		_ = d.Sync()
		_ = d.Close()
	}
	return nil
}

func writeJSON(path string, value any, backup bool) error {
	b, e := json.MarshalIndent(value, "", "  ")
	if e != nil {
		return e
	}
	b = append(b, '\n')
	if backup {
		if old, e := os.ReadFile(path); e == nil {
			if _, err := decodeDatabase(old); err != nil {
				return fmt.Errorf("Refusing to replace invalid %s or its backup: %w", filepath.Base(path), err)
			}
			if e = atomicWrite(path+".bak", old); e != nil {
				return e
			}
		} else if e != nil && !errors.Is(e, os.ErrNotExist) {
			return e
		}
	}
	return atomicWrite(path, b)
}

func prepareDataDir(dir string) error {
	permissionError := func(path string, err error) error {
		return fmt.Errorf("Cannot prepare %s for UID %d, GID %d: %w. Check that the data mount is writable and its owner matches the process user", path, os.Geteuid(), os.Getegid(), err)
	}
	for _, path := range []string{dir, filepath.Join(dir, "icons")} {
		if err := os.MkdirAll(path, 0700); err != nil {
			return permissionError(path, err)
		}
		info, err := os.Lstat(path)
		if err != nil {
			return permissionError(path, err)
		}
		if !info.IsDir() {
			return permissionError(path, errors.New("Expected a directory without symbolic links"))
		}
		if info.Mode().Perm() != 0700 {
			if err := os.Chmod(path, 0700); err != nil {
				return permissionError(path, err)
			}
		}
		f, err := os.CreateTemp(path, ".sat-permission-*")
		if err != nil {
			return permissionError(path, err)
		}
		name := f.Name()
		closeErr := f.Close()
		removeErr := os.Remove(name)
		if closeErr != nil {
			return permissionError(path, closeErr)
		}
		if removeErr != nil {
			return permissionError(path, removeErr)
		}
	}
	return nil
}

func (a *App) saveLocked() error {
	for id, g := range a.db.Games {
		g.normalize()
		a.db.Games[id] = g
	}
	return writeJSON(filepath.Join(a.dir, "games.json"), a.db, true)
}

func (a *App) saveGamesLocked(updates map[string]Game) error {
	previous := a.db.Games
	a.db.Games = maps.Clone(previous)
	maps.Copy(a.db.Games, updates)
	if err := a.saveLocked(); err != nil {
		a.db.Games = previous
		return err
	}
	return nil
}
