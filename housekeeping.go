package main

import (
	"log"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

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
