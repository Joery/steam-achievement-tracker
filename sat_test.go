package main

import (
	"path/filepath"
	"testing"
)

func TestPersistence(t *testing.T) {
	p := filepath.Join(t.TempDir(), "games.json")
	d := Database{Version: 1, Games: map[string]Game{"123": {Name: "Original"}}}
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
