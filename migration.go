package main

import (
	"fmt"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

func (g *Game) normalize() {
	if g.Known {
		g.UnlockedKnown, g.TotalKnown = false, false
	}
	if len(g.Sets) > 0 {
		g.LegacySteamComplete = nil
	}
}

func cleanupData(dir string, games map[string]Game, dbExists bool) {
	for _, folder := range []string{dir, filepath.Join(dir, "icons")} {
		entries, err := os.ReadDir(folder)
		if err != nil {
			log.Print("Cache housekeeping: ", err)
			continue
		}
		for _, entry := range entries {
			if !entry.Type().IsRegular() {
				continue
			}
			name := entry.Name()
			_, tempErr := strconv.ParseUint(strings.TrimPrefix(name, ".sat-"), 10, 64)
			remove := strings.HasPrefix(name, ".sat-") && tempErr == nil
			if dbExists && folder != dir && strings.HasSuffix(name, ".jpg") {
				id := strings.TrimSuffix(name, ".jpg")
				_, exists := games[id]
				remove = remove || (validAppID(id) && !exists)
			}
			if remove {
				if err := os.Remove(filepath.Join(folder, name)); err != nil {
					log.Print("Cache housekeeping: ", err)
				}
			}
		}
	}
}

var oldAchievementSummary = regexp.MustCompile(`(\d+ with achievements) \(\d+ completed, \d+ not started\)`)
var oldUnknownSummary = regexp.MustCompile(`(\d+) personal data unavailable · (\d+) support unknown`)

func shortSyncMessage(msg string) string {
	msg = strings.ReplaceAll(msg, "Synchronization", "Sync")
	msg = strings.ReplaceAll(msg, "synchronization", "sync")
	msg = oldAchievementSummary.ReplaceAllString(msg, "$1")
	return oldUnknownSummary.ReplaceAllStringFunc(msg, func(value string) string {
		fields := oldUnknownSummary.FindStringSubmatch(value)
		a, _ := strconv.Atoi(fields[1])
		b, _ := strconv.Atoi(fields[2])
		return fmt.Sprintf("%d unknown", a+b)
	})
}
