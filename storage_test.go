package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestPersistence(t *testing.T) {
	p := filepath.Join(t.TempDir(), "games.json")
	d := Database{Version: databaseSchema, Games: map[string]Game{"123": {Name: "Original"}}}
	if e := writeJSON(p, d, true); e != nil {
		t.Fatal(e)
	}
	d.Games["123"] = Game{Name: "Updated"}
	if e := writeJSON(p, d, true); e != nil {
		t.Fatal(e)
	}
	var old Database
	if e := readJSON(p+".bak", &old); e != nil || old.Games["123"].Name != "Original" {
		t.Fatal(old, e)
	}
}

func TestDataDirectoryPermissions(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "data")
	if err := prepareDataDir(dir); err != nil {
		t.Fatal(err)
	}
	if info, err := os.Stat(filepath.Join(dir, "icons")); err != nil || !info.IsDir() {
		t.Fatal("Icons directory not created", err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 1 {
		t.Fatal("Permission probe left files behind", entries, err)
	}
	if err = os.WriteFile(filepath.Join(dir, "file"), []byte("Not a directory"), 0600); err != nil {
		t.Fatal(err)
	}
	if err = prepareDataDir(filepath.Join(dir, "file")); err == nil || !strings.Contains(err.Error(), "UID") || !strings.Contains(err.Error(), "GID") || !strings.Contains(err.Error(), filepath.Join(dir, "file")) {
		t.Fatal("Missing permission error", err)
	}
}

func TestHousekeepingWithoutDatabase(t *testing.T) {
	dir := t.TempDir()
	if err := prepareDataDir(dir); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "icons", "101.jpg")
	if err := os.WriteFile(path, testJPEG(t, 32, 32), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := newApp(context.Background(), dir, newSteamClient()); err != nil {
		t.Fatal(err)
	}
	if !validCachedIcon(path) {
		t.Fatal("Icon removed without a database")
	}
}
