package main

import (
	"testing"
	"time"
)

func TestAnnualStats(t *testing.T) {
	db := Database{Games: map[string]Game{"1": {Tracked: true, EverCompleted: true, LastCompleted: "2026-01-01"}, "2": {Tracked: true, Sets: []AchievementSet{{ID: "base", Base: true, LastCompleted: "2025-01-01"}, {ID: "dlc", LastCompleted: "2026-01-01"}, {ID: "dlc", LastCompleted: "2026-01-01"}}}, "3": {Tracked: true, EverCompleted: true}}}
	years, unknown := annualStats(db, time.UTC)
	if len(years) != 2 || years[0] != (YearStat{2026, 1, 1}) || years[1] != (YearStat{2025, 1, 0}) || unknown != 1 {
		t.Fatalf("%+v / %d", years, unknown)
	}
}

func TestAnnualStatsAccountAndFirstUnlockYears(t *testing.T) {
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	db := Database{AccountCreated: "2018-01-01T00:00:00Z", Games: map[string]Game{
		"101": {Tracked: true, EverCompleted: true, FirstAchievement: "2019-01-01", LastCompleted: "2024-01-01"},
		"102": {Tracked: true, Sets: []AchievementSet{{ID: "base", Base: true, LastCompleted: "2025-01-01"}, {ID: "dlc", LastCompleted: "2026-01-01"}, {ID: "dlc", LastCompleted: "2026-01-01"}}},
		"103": {Tracked: true, Hidden: true, EverCompleted: true, LastCompleted: "2026-01-01"},
		"104": {FirstAchievement: "2020-01-01", LastAchievement: "2024-01-01"},
	}}
	years, unknown, games, sets := annualStatsWithYears(db, time.UTC, now)
	if len(years) != 9 || years[0] != (YearStat{2026, 0, 1}) || years[1] != (YearStat{2025, 1, 0}) || years[3] != (YearStat{2023, 0, 0}) || years[len(years)-1] != (YearStat{2018, 0, 0}) || unknown != 0 || games != 2 || sets != 1 {
		t.Fatalf("Account years: %+v, %d %d %d", years, unknown, games, sets)
	}
	db.AccountCreated = ""
	years, _, _, _ = annualStatsWithYears(db, time.UTC, now)
	if len(years) != 8 || years[len(years)-1].Year != 2019 {
		t.Fatalf("Fallback years: %+v", years)
	}
	db.Games = map[string]Game{"101": {Tracked: true, EverCompleted: true, LastCompleted: "2024-01-01"}}
	years, _, _, _ = annualStatsWithYears(db, time.UTC, now)
	if len(years) != 3 || years[2].Year != 2024 {
		t.Fatal(years)
	}
}

func TestEarliestAchievementDate(t *testing.T) {
	tests := []struct {
		first, next, want string
	}{
		{"", "2026-01-01T00:00:00Z", "2026-01-01T00:00:00Z"},
		{"2026-01-01", "2025-01-01T00:00:00Z", "2025-01-01T00:00:00Z"},
		{"2025-01-01", "2026-01-01T00:00:00Z", "2025-01-01"},
		{"2026-01-01", "", "2026-01-01"},
	}
	for _, tt := range tests {
		if got := earlierDate(tt.first, tt.next); got != tt.want {
			t.Fatalf("Unexpected result from earlierDate(%q, %q) = %q, want %q", tt.first, tt.next, got, tt.want)
		}
	}
}
