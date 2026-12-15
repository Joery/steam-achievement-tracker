package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

type Config struct {
	Version      int    `json:"schema_version"`
	SteamID      string `json:"steam_id"`
	SteamName    string `json:"steam_name"`
	APIKey       string `json:"steam_api_key"`
	PasswordSalt string `json:"password_salt"`
	PasswordHash string `json:"password_hash"`
	TimeZone     string `json:"time_zone"`
}

type AchievementSet struct {
	ID               string `json:"id"`
	Name             string `json:"name"`
	Base             bool   `json:"base"`
	Unlocked         int    `json:"unlocked"`
	Total            int    `json:"total"`
	LastAchievement  string `json:"last_achievement,omitempty"`
	LastCompleted    string `json:"last_completed,omitempty"`
	OfficialComplete *bool  `json:"steam_complete,omitempty"`
}

type Game struct {
	Name            string           `json:"name"`
	MyTotal         int              `json:"my_total"`
	GameTotal       int              `json:"game_total"`
	Known           bool             `json:"counts_known"`
	UnlockedKnown   bool             `json:"unlocked_known,omitempty"`
	TotalKnown      bool             `json:"total_known,omitempty"`
	Tracked         bool             `json:"tracked"`
	EverCompleted   bool             `json:"ever_completed"`
	LastAchievement string           `json:"last_achievement,omitempty"`
	LastCompleted   string           `json:"last_completed,omitempty"`
	IconHash        string           `json:"icon_hash,omitempty"`
	LastChecked     string           `json:"last_checked,omitempty"`
	Error           string           `json:"sync_error,omitempty"`
	Warning         string           `json:"sync_warning,omitempty"`
	SteamComplete   *bool            `json:"steam_complete,omitempty"`
	Sets            []AchievementSet `json:"sets,omitempty"`
}

type Database struct {
	Version  int             `json:"schema_version"`
	Games    map[string]Game `json:"games"`
	LastSync string          `json:"last_sync,omitempty"`
}

func (g Game) HasUnlocked() bool { return g.Known || g.UnlockedKnown }

func (g Game) HasTotal() bool { return g.Known || g.TotalKnown }

func (g Game) Complete() bool { return g.Known && g.GameTotal > 0 && g.MyTotal == g.GameTotal }

func (g Game) Status() string {
	if !g.Known {
		return "Unknown"
	}
	if g.Complete() {
		return "Completed"
	}
	if g.EverCompleted {
		return "Recomplete"
	}
	return "In progress"
}

func (g Game) Percent() int {
	if !g.Known || g.GameTotal <= 0 {
		return 0
	}
	return min(100, 100*g.MyTotal/g.GameTotal)
}

func timestamp(t time.Time) string { return t.UTC().Format(time.RFC3339) }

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
		if old, e := os.ReadFile(path); e == nil && json.Valid(old) {
			if e = atomicWrite(path+".bak", old); e != nil {
				return e
			}
		} else if e != nil && !errors.Is(e, os.ErrNotExist) {
			return e
		}
	}
	return atomicWrite(path, b)
}

func validAppID(id string) bool {
	if len(id) == 0 || len(id) > 10 || id[0] == '0' {
		return false
	}
	var n uint64
	for _, c := range id {
		if c < '0' || c > '9' {
			return false
		}
		n = n*10 + uint64(c-'0')
	}
	return n <= 4294967295
}

func validSteamID(id string) bool {
	if len(id) != 17 {
		return false
	}
	for _, c := range id {
		if c < '0' || c > '9' {
			return false
		}
	}
	return strings.HasPrefix(id, "7656")
}

func validHex(s string, n int) bool {
	if len(s) != n {
		return false
	}
	for _, c := range s {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f' || c >= 'A' && c <= 'F') {
			return false
		}
	}
	return true
}

func formatDate(value string, tz *time.Location) string {
	if value == "" {
		return "-"
	}
	if t, e := time.Parse(time.RFC3339, value); e == nil {
		return t.In(tz).Format("2006-01-02")
	}
	if _, e := time.Parse("2006-01-02", value); e == nil {
		return value
	}
	return "-"
}
