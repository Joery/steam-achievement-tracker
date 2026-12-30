package main

import (
	"sort"
	"time"
)

type YearStat struct {
	Year      int
	Games     int
	ExtraSets int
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
			date := s.LastCompleted
			if s.Base && g.SetsStale && date == "" {
				date = g.LastCompleted
			}
			add(date, s.Base)
		}
		if g.SetsStale && !baseCounted && (g.EverCompleted || g.Complete()) {
			add(g.LastCompleted, true)
		}
	}
	out := make([]YearStat, 0, len(years))
	for _, s := range years {
		out = append(out, s)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Year > out[j].Year })
	return out, unknown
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
