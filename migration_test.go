package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestV01JSONCompatible(t *testing.T) {
	var db Database
	if e := json.Unmarshal([]byte(`{"schema_version":1,"games":{"123":{"name":"Old","my_total":66,"game_total":66,"counts_known":true,"tracked":true,"ever_completed":true}}}`), &db); e != nil || !db.Games["123"].Complete() || db.Games["123"].Hidden {
		t.Fatal(e, db)
	}
}

func TestDatabaseSchemaMigration(t *testing.T) {
	dir := t.TempDir()
	c := Config{Version: 1, SteamID: "76561198000000000", SteamName: "Old account name", APIKey: strings.Repeat("a", 32), PasswordHash: strings.Repeat("b", 64), PasswordSalt: strings.Repeat("c", 64), TimeZone: "Europe/Amsterdam"}
	if err := writeJSON(filepath.Join(dir, "config.json"), diskConfig{Config: c, LegacyAPIKey: c.APIKey}, false); err != nil {
		t.Fatal(err)
	}
	const rawDB = `{
		"schema_version": 1,
		"last_sync": "2026-01-01T00:00:00Z",
		"last_summary": "Sync finished with warnings: 4 games · 3 with achievements (1 completed, 1 not started) · 0 without achievements · 1 unknown",
		"account_created": "2020-01-01T00:00:00Z",
		"profile_name": "Updated account name",
		"games": {
			"101": {"name":"Hidden historical game","name_override":true,"discovery":"manual","my_total":2,"game_total":3,"counts_known":true,"unlocked_known":true,"total_known":true,"tracked":true,"hidden":true,"achievement_source":"modern","ever_completed":true,"last_completed":"2025-01-01","first_achievement":"2024-01-01","last_achievement":"2026-01-01","steam_complete":false,"sets":[{"id":"0","name":"Base game","base":true,"unlocked":2,"total":2,"last_completed":"2025-01-01","steam_complete":true,"steam_eligible":true},{"id":"1","name":"DLC","base":false,"unlocked":0,"total":1,"steam_complete":false,"steam_eligible":true}]},
			"102": {"name":"Unknown personal counts","my_total":0,"game_total":8,"counts_known":false,"total_known":true,"tracked":false,"ever_completed":false,"achievement_source":"legacy"},
			"103": {"name":"Historical no sets","my_total":1,"game_total":1,"counts_known":true,"tracked":true,"ever_completed":true,"last_completed":"2026-01-01","steam_complete":true},
			"104": {"name":"Stale group data","my_total":0,"game_total":2,"counts_known":true,"tracked":true,"ever_completed":false,"sets_stale":true,"steam_complete":true,"sets":[{"id":"0","name":"Base game","base":true,"unlocked":2,"total":2,"steam_complete":true}]}
		}
	}`
	if err := os.WriteFile(filepath.Join(dir, "games.json"), []byte(rawDB), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(dir, "icons"), 0700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"101.jpg", "102.jpg", "999.jpg", ".sat-123456", ".sat-user-notes", "unrelated.jpg"} {
		if err := os.WriteFile(filepath.Join(dir, "icons", name), testJPEG(t, 32, 32), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, ".sat-123456"), []byte("Unfinished write"), 0600); err != nil {
		t.Fatal(err)
	}
	a, err := newApp(context.Background(), dir, newSteamClient())
	if err != nil {
		t.Fatal(err)
	}
	if a.config.SteamName != "Updated account name" || a.config.APIKey != c.APIKey || a.config.PasswordHash != c.PasswordHash || a.config.PasswordSalt != c.PasswordSalt {
		t.Fatal("Configuration migration changed credentials or lost profile name")
	}
	var saved struct {
		Version int                                   `json:"schema_version"`
		Games   map[string]map[string]json.RawMessage `json:"games"`
	}
	dbBytes, err := os.ReadFile(filepath.Join(dir, "games.json"))
	if err != nil {
		t.Fatal(err)
	}
	for _, field := range []string{`"achievement_source"`, `"steam_eligible"`, `"profile_name"`, `"unlocked_known"`} {
		if bytes.Contains(dbBytes, []byte(field)) {
			t.Fatal("Obsolete field persisted", field)
		}
	}
	if err := json.Unmarshal(dbBytes, &saved); err != nil || saved.Version != databaseSchema {
		t.Fatal("Database migration failed", err)
	}
	if _, exists := saved.Games["101"]["steam_complete"]; exists {
		t.Fatal("Duplicate game-level status persisted")
	}
	if _, exists := saved.Games["101"]["total_known"]; exists {
		t.Fatal("Duplicate count flag persisted")
	}
	if _, exists := saved.Games["102"]["total_known"]; !exists {
		t.Fatal("Partial count flag lost")
	}
	g := a.db.Games["101"]
	status, sets := g.OfficialStatus()
	if !g.Hidden || !g.NameOverride || !g.Tracked || g.Status() != "Recomplete" || status == nil || !*status || sets != "1/2 sets" || g.LastCompleted != "2025-01-01" || g.FirstAchievement != "2024-01-01" {
		t.Fatal("Historical state lost")
	}
	if status, _ := a.db.Games["103"].OfficialStatus(); status == nil || !*status {
		t.Fatal("Older game-only status lost")
	}
	if status, _ := a.db.Games["104"].OfficialStatus(); status != nil {
		t.Fatal("Stale status became authoritative")
	}
	if !a.db.Games["102"].HasTotal() || a.db.Games["102"].HasUnlocked() {
		t.Fatal("Partial count changed")
	}
	if got := a.db.LastSummary; got != "Sync finished with warnings: 4 games · 3 with achievements · 0 without achievements · 1 unknown" {
		t.Fatal(got)
	}
	backup, err := os.ReadFile(filepath.Join(dir, "games.json.bak"))
	if err != nil || string(backup) != rawDB {
		t.Fatal("Migration backup not preserved", err)
	}
	for _, file := range []string{"icons/101.jpg", "icons/102.jpg", "icons/unrelated.jpg", "icons/.sat-user-notes"} {
		if _, err := os.Stat(filepath.Join(dir, file)); err != nil {
			t.Fatal("Unexpected removal", file, err)
		}
	}
	for _, file := range []string{"icons/999.jpg", "icons/.sat-123456", ".sat-123456"} {
		if _, err := os.Stat(filepath.Join(dir, file)); !os.IsNotExist(err) {
			t.Fatal("Obsolete file not removed", file, err)
		}
	}
	b, err := newApp(context.Background(), dir, newSteamClient())
	if err != nil || !reflect.DeepEqual(b.db, a.db) || b.config.SteamName != a.config.SteamName {
		t.Fatal("Volume restart lost state", err)
	}
	backup, err = os.ReadFile(filepath.Join(dir, "games.json.bak"))
	if err != nil || string(backup) != rawDB {
		t.Fatal("Restart replaced migration backup", err)
	}
}

func TestUpgradeFromV010(t *testing.T) {
	dir := t.TempDir()
	const rawConfig = `{
		"schema_version": 1,
		"steam_id": "76561198000000000",
		"steam_name": "Original account",
		"steam_api_key": "0123456789abcdef0123456789abcdef",
		"password_salt": "abababababababababababababababababababababababababababababababab",
		"password_hash": "6303424f75d12fd56e10e63e3b287a2fdd114a393b195a9595cf390c2c992b44",
		"time_zone": "Europe/Amsterdam"
	}`
	const rawDB = `{
		"schema_version": 1,
		"last_sync": "2026-01-01T00:00:00Z",
		"games": {
			"101": {"name":"Completed game","my_total":10,"game_total":10,"counts_known":true,"tracked":true,"ever_completed":true,"last_achievement":"2026-01-01","last_completed":"2026-01-01","steam_complete":true},
			"102": {"name":"Reopened game","my_total":10,"game_total":12,"counts_known":true,"tracked":true,"ever_completed":true,"last_achievement":"2025-01-01","last_completed":"2025-01-01","sync_warning":"Partial definitions"},
			"103": {"name":"Unavailable game","my_total":0,"game_total":5,"counts_known":false,"total_known":true,"tracked":true,"ever_completed":false,"sync_error":"Personal data unavailable"},
			"104": {"name":"Untracked game","my_total":0,"game_total":3,"counts_known":true,"tracked":false,"ever_completed":false}
		}
	}`
	for name, data := range map[string]string{"config.json": rawConfig, "games.json": rawDB} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Mkdir(filepath.Join(dir, "icons"), 0700); err != nil {
		t.Fatal(err)
	}
	icon := testJPEG(t, 32, 32)
	if err := os.WriteFile(filepath.Join(dir, "icons", "101.jpg"), icon, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "icons", "102.jpg"), testJPEG(t, 184, 69), 0600); err != nil {
		t.Fatal(err)
	}
	a, err := newApp(context.Background(), dir, newSteamClient())
	if err != nil {
		t.Fatal(err)
	}
	c := *a.config
	if c.Version != configSchema || c.APIKey != testAPIKey || c.SteamName != "Original account" || c.TimeZone != "Europe/Amsterdam" || c.intervalHours() != defaultSyncInterval || !verifyPassword(c, testPassword) {
		t.Fatal("Direct upgrade changed account, password or default settings")
	}
	if c.PasswordHash != "6303424f75d12fd56e10e63e3b287a2fdd114a393b195a9595cf390c2c992b44" || c.PasswordSalt != strings.Repeat("ab", 32) {
		t.Fatal("Original password hash or salt changed")
	}
	if a.db.Version != databaseSchema || a.db.LastSync != "2026-01-01T00:00:00Z" || len(a.db.Games) != 4 {
		t.Fatal("Original database was not migrated")
	}
	completed := a.db.Games["101"]
	official, _ := completed.OfficialStatus()
	if !completed.Complete() || !completed.Tracked || !completed.EverCompleted || completed.LastAchievement != "2026-01-01" || completed.LastCompleted != "2026-01-01" || official == nil || !*official {
		t.Fatal("Completed history changed")
	}
	reopened := a.db.Games["102"]
	if reopened.Status() != "Recomplete" || !reopened.Tracked || reopened.MyTotal != 10 || reopened.GameTotal != 12 || reopened.LastCompleted != "2025-01-01" || reopened.Warning != "Partial definitions" {
		t.Fatal("Recompletion history changed")
	}
	unavailable := a.db.Games["103"]
	if unavailable.HasUnlocked() || !unavailable.HasTotal() || unavailable.GameTotal != 5 || unavailable.Error != "Personal data unavailable" || !unavailable.Tracked {
		t.Fatal("Partial counts or unavailable status changed")
	}
	if untracked := a.db.Games["104"]; untracked.Tracked || !untracked.Known || untracked.GameTotal != 3 {
		t.Fatal("Untracked game changed")
	}
	cached, err := os.ReadFile(filepath.Join(dir, "icons", "101.jpg"))
	if err != nil || !bytes.Equal(cached, icon) {
		t.Fatal("Valid cached icon was changed", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "icons", "102.jpg")); !os.IsNotExist(err) {
		t.Fatal("Invalid icon was not removed", err)
	}
	backup, err := os.ReadFile(filepath.Join(dir, "games.json.bak"))
	if err != nil || string(backup) != rawDB {
		t.Fatal("Original database backup was not preserved", err)
	}
	disk, err := os.ReadFile(filepath.Join(dir, "config.json"))
	if err != nil || bytes.Contains(disk, []byte(testAPIKey)) || bytes.Contains(disk, []byte(`"steam_api_key"`)) || !bytes.Contains(disk, []byte(`"steam_api_key_encrypted"`)) {
		t.Fatal("Legacy key was not migrated to encrypted storage", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "config.json.bak")); !os.IsNotExist(err) {
		t.Fatal("Plaintext configuration backup was created", err)
	}
	restarted, err := newApp(context.Background(), dir, newSteamClient())
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(*restarted.config, c) || !reflect.DeepEqual(restarted.db, a.db) {
		t.Fatal("Restart after direct upgrade changed saved state")
	}
}

func TestMigrationRejectsUnsupportedDatabase(t *testing.T) {
	dir := t.TempDir()
	credentialFixture(t, dir, true)
	configPath := filepath.Join(dir, "config.json")
	original, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatal(err)
	}
	invalidDatabases := []string{
		`{"schema_version":999,"games":{}}`,
		`{"schema_version":1,"games":`,
	}
	for _, raw := range invalidDatabases {
		dbPath := filepath.Join(dir, "games.json")
		if err := os.WriteFile(dbPath, []byte(raw), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := newApp(context.Background(), dir, newSteamClient()); err == nil {
			t.Fatal("Invalid or unsupported database accepted")
		}
		saved, err := os.ReadFile(dbPath)
		if err != nil || string(saved) != raw {
			t.Fatal("Rejected database was overwritten", err)
		}
		saved, err = os.ReadFile(configPath)
		if err != nil || !bytes.Equal(saved, original) {
			t.Fatal("Configuration changed despite failed database load", err)
		}
		if _, err := os.Stat(filepath.Join(dir, "secret.key")); !os.IsNotExist(err) {
			t.Fatal("Unexpected key created during failed migration", err)
		}
	}
}

func TestMigrationRejectsInvalidLegacyConfig(t *testing.T) {
	tests := []struct {
		name, key string
		version   int
	}{
		{"Unsupported schema", testAPIKey, 999},
		{"Invalid plaintext key", "invalid", 1},
		{"Missing plaintext key", "", 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			c := Config{Version: tt.version, SteamID: "76561198000000000", TimeZone: "UTC", PasswordSalt: strings.Repeat("a", 64), PasswordHash: strings.Repeat("b", 64)}
			path := filepath.Join(dir, "config.json")
			if err := writeJSON(path, diskConfig{Config: c, LegacyAPIKey: tt.key}, false); err != nil {
				t.Fatal(err)
			}
			before, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := newApp(context.Background(), dir, newSteamClient()); err == nil {
				t.Fatal("Invalid configuration accepted")
			}
			after, err := os.ReadFile(path)
			if err != nil || !bytes.Equal(before, after) {
				t.Fatal("Rejected configuration was overwritten", err)
			}
			if _, err := os.Stat(filepath.Join(dir, "secret.key")); !os.IsNotExist(err) {
				t.Fatal("Unexpected replacement key", err)
			}
		})
	}
}
