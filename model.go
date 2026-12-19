package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

const databaseSchema = 2
const defaultSyncInterval = 8

type Config struct {
	Version         int    `json:"schema_version"`
	SteamID         string `json:"steam_id"`
	SteamName       string `json:"steam_name"`
	APIKey          string `json:"-"`
	EncryptedAPIKey string `json:"steam_api_key_encrypted,omitempty"`
	PasswordSalt    string `json:"password_salt"`
	PasswordHash    string `json:"password_hash"`
	TimeZone        string `json:"time_zone"`
	SyncInterval    *int   `json:"sync_interval_hours,omitempty"`
}

type AchievementSet struct {
	ID                  string `json:"id"`
	Name                string `json:"name"`
	Base                bool   `json:"base"`
	Unlocked            int    `json:"unlocked"`
	Total               int    `json:"total"`
	LastAchievement     string `json:"last_achievement,omitempty"`
	LastCompleted       string `json:"last_completed,omitempty"`
	OfficialComplete    *bool  `json:"steam_complete,omitempty"`
	OfficialCompletedAt string `json:"steam_completed_at,omitempty"`
}

type Game struct {
	Hidden              bool             `json:"hidden,omitempty"`
	IconAttempt         string           `json:"icon_attempt,omitempty"`
	Name                string           `json:"name"`
	NameOverride        bool             `json:"name_override,omitempty"`
	Discovery           string           `json:"discovery,omitempty"`
	MyTotal             int              `json:"my_total"`
	GameTotal           int              `json:"game_total"`
	Known               bool             `json:"counts_known"`
	UnlockedKnown       bool             `json:"unlocked_known,omitempty"`
	TotalKnown          bool             `json:"total_known,omitempty"`
	Tracked             bool             `json:"tracked"`
	HasStats            bool             `json:"has_community_visible_stats,omitempty"`
	Playtime            int              `json:"playtime_forever,omitempty"`
	EverCompleted       bool             `json:"ever_completed"`
	LastAchievement     string           `json:"last_achievement,omitempty"`
	LastCompleted       string           `json:"last_completed,omitempty"`
	IconHash            string           `json:"icon_hash,omitempty"`
	LastChecked         string           `json:"last_checked,omitempty"`
	Error               string           `json:"sync_error,omitempty"`
	Warning             string           `json:"sync_warning,omitempty"`
	LegacySteamComplete *bool            `json:"steam_complete,omitempty"`
	Sets                []AchievementSet `json:"sets,omitempty"`
	SetsStale           bool             `json:"sets_stale,omitempty"`
	IconError           string           `json:"icon_error,omitempty"`
	FirstAchievement    string           `json:"first_achievement,omitempty"`
}

type Database struct {
	LastSummary    string          `json:"last_summary,omitempty"`
	Version        int             `json:"schema_version"`
	Games          map[string]Game `json:"games"`
	LastSync       string          `json:"last_sync,omitempty"`
	AccountCreated string          `json:"account_created,omitempty"`
	AvatarHash     string          `json:"avatar_hash,omitempty"`
}

type YearStat struct {
	Year      int
	Games     int
	ExtraSets int
}

func (g Game) OfficialStatus() (*bool, string) {
	if g.SetsStale {
		return nil, ""
	}
	if len(g.Sets) == 0 {
		return g.LegacySteamComplete, ""
	}
	return steamCompletion(g.Sets)
}

func (g *Game) normalize() {
	if g.Known {
		g.UnlockedKnown, g.TotalKnown = false, false
	}
	if len(g.Sets) > 0 {
		g.LegacySteamComplete = nil
	}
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

func yearOf(value string, tz *time.Location) int {
	if t, e := time.Parse("2006-01-02", value); e == nil {
		return t.Year()
	}
	if t, e := time.Parse(time.RFC3339, value); e == nil {
		return t.In(tz).Year()
	}
	return 0
}

func annualStats(db Database, tz *time.Location) ([]YearStat, int) {
	years := map[int]YearStat{}
	unknown := 0
	add := func(date string, base bool) {
		y := yearOf(date, tz)
		if y == 0 {
			unknown++
			return
		}
		s := years[y]
		s.Year = y
		if base {
			s.Games++
		} else {
			s.ExtraSets++
		}
		years[y] = s
	}
	for _, g := range db.Games {
		if !g.Tracked || g.Hidden {
			continue
		}
		if len(g.Sets) == 0 {
			if g.EverCompleted || g.Complete() {
				add(g.LastCompleted, true)
			}
			continue
		}
		seen := map[string]bool{}
		baseCounted := false
		for _, s := range g.Sets {
			if s.ID == "" || seen[s.ID] {
				continue
			}
			seen[s.ID] = true
			if s.LastCompleted == "" && !(s.Total > 0 && s.Unlocked == s.Total) {
				continue
			}
			if s.Base && baseCounted {
				continue
			}
			if s.Base {
				baseCounted = true
			}
			add(s.LastCompleted, s.Base)
		}
	}
	out := make([]YearStat, 0, len(years))
	for _, s := range years {
		out = append(out, s)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Year > out[j].Year })
	return out, unknown
}

func displayDate(value string, tz *time.Location) string {
	if t, e := time.Parse("2006-01-02", formatDate(value, tz)); e == nil {
		return t.Format("02/01/2006")
	}
	return "—"
}

func displayTime(value string, tz *time.Location) string {
	if t, e := time.Parse(time.RFC3339, value); e == nil {
		return t.In(tz).Format("02/01/2006 15:04:05")
	}
	return ""
}

func prepareDataDir(dir string) error {
	permissionError := func(path string, err error) error {
		return fmt.Errorf("Data directory %s is not writable by the container user (UID %d, GID %d): %w", path, os.Geteuid(), os.Getegid(), err)
	}
	if err := os.MkdirAll(dir, 0700); err != nil {
		return permissionError(dir, err)
	}
	if err := os.Chmod(dir, 0700); err != nil {
		info, statErr := os.Stat(dir)
		if statErr != nil || info.Mode().Perm()&0077 != 0 {
			return permissionError(dir, err)
		}
	}
	icons := filepath.Join(dir, "icons")
	if err := os.MkdirAll(icons, 0700); err != nil {
		return permissionError(icons, err)
	}
	for _, path := range []string{dir, icons} {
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

func steamCompletion(sets []AchievementSet) (*bool, string) {
	if len(sets) == 0 {
		return nil, ""
	}
	completed, known := 0, 0
	for _, set := range sets {
		if set.OfficialComplete != nil {
			known++
			if *set.OfficialComplete {
				completed++
			}
		}
	}
	noun := "sets"
	if len(sets) == 1 {
		noun = "set"
	}
	count := fmt.Sprintf("%d/%d %s", completed, len(sets), noun)
	if known < len(sets) {
		if completed > 0 {
			count = fmt.Sprintf("%d+/%d %s", completed, len(sets), noun)
		} else {
			count = fmt.Sprintf("—/%d %s", len(sets), noun)
		}
	}
	if completed > 0 {
		value := true
		return &value, count
	}
	if known == len(sets) {
		value := false
		return &value, count
	}
	return nil, count
}

func validSyncInterval(hours int) bool {
	switch hours {
	case 0, 1, 2, 4, 8, 12, 24, 48:
		return true
	}
	return false
}

func (c Config) intervalHours() int {
	if c.SyncInterval == nil || !validSyncInterval(*c.SyncInterval) {
		return defaultSyncInterval
	}
	return *c.SyncInterval
}

func earlierDate(a, b string) string {
	parse := func(v string) time.Time {
		if t, e := time.Parse(time.RFC3339, v); e == nil {
			return t
		}
		if t, e := time.Parse("2006-01-02", v); e == nil {
			return t
		}
		return time.Time{}
	}
	x, y := parse(a), parse(b)
	if y.IsZero() {
		return a
	}
	if x.IsZero() || y.Before(x) {
		return b
	}
	return a
}

func annualStatsWithYears(db Database, tz *time.Location, now time.Time) ([]YearStat, int, int, int) {
	stats, unknown := annualStats(db, tz)
	byYear := make(map[int]YearStat, len(stats))
	start := yearOf(db.AccountCreated, tz)
	end := now.In(tz).Year()
	if start < 2003 || start > end {
		start = 0
	}
	observe := func(date string) {
		year := yearOf(date, tz)
		if year >= 2003 && year <= end && (start == 0 || year < start) {
			start = year
		}
	}
	if start == 0 {
		for _, g := range db.Games {
			observe(g.FirstAchievement)
			observe(g.LastAchievement)
			observe(g.LastCompleted)
			for _, set := range g.Sets {
				observe(set.LastAchievement)
				observe(set.LastCompleted)
				observe(set.OfficialCompletedAt)
			}
		}
	}
	games, sets := 0, 0
	for _, stat := range stats {
		byYear[stat.Year] = stat
		games += stat.Games
		sets += stat.ExtraSets
	}
	if start > 0 {
		for year := start; year <= end; year++ {
			if _, ok := byYear[year]; !ok {
				byYear[year] = YearStat{Year: year}
			}
		}
	}
	stats = stats[:0]
	for _, stat := range byYear {
		stats = append(stats, stat)
	}
	sort.Slice(stats, func(i, j int) bool { return stats[i].Year > stats[j].Year })
	return stats, unknown, games, sets
}
