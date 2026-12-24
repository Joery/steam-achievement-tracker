package main

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

func TestContainerID(t *testing.T) {
	const key = "SAT_TEST_CONTAINER_ID"
	t.Setenv(key, "")
	if err := os.Unsetenv(key); err != nil {
		t.Fatal(err)
	}
	if id, err := containerID(key); err != nil || id != 10001 {
		t.Fatal("Unexpected default container ID", id, err)
	}
	for _, raw := range []string{"", "0", "00", "01000", "-1", "+1", " 1000", "1000:1000", "abc", "2147483648"} {
		t.Setenv(key, raw)
		if _, err := containerID(key); err == nil || !strings.Contains(err.Error(), key) {
			t.Errorf("Expected an error identifying the invalid ID %q", raw)
		}
	}
	t.Setenv(key, "1000")
	if id, err := containerID(key); err != nil || id != 1000 {
		t.Fatal("Unexpected custom container ID", id, err)
	}
}

func TestContainerStorageScope(t *testing.T) {
	dir := t.TempDir()
	uid, gid := os.Geteuid(), os.Getegid()
	if changed, err := prepareContainerStorage(dir, uid, gid); err != nil || changed != 0 {
		t.Fatal("Unexpected change to empty storage", changed, err)
	}
	for _, name := range []string{"icons", "other"} {
		if err := os.Mkdir(filepath.Join(dir, name), 0700); err != nil {
			t.Fatal(err)
		}
	}
	files := []string{"config.json", "secret.key", "games.json", "games.json.bak", "avatar.jpg", "icons/101.jpg"}
	others := []string{"keep.txt", "other/games.json", "icons/other.jpg", "icons/4294967296.jpg"}
	for _, name := range append(files, others...) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(name), 0600); err != nil {
			t.Fatal(err)
		}
	}
	root, err := os.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	want := map[string]bool{dir: true, filepath.Join(dir, "icons"): true}
	for _, name := range files {
		want[filepath.Join(dir, name)] = true
	}
	err = visitContainerDir(root, false, func(file *os.File, _ *syscall.Stat_t) error {
		if !want[file.Name()] {
			t.Errorf("Unexpected ownership target %s", file.Name())
		}
		delete(want, file.Name())
		return nil
	})
	if err != nil || len(want) != 0 {
		t.Fatal("Incorrect storage selection", want, err)
	}
	if changed, err := prepareContainerStorage(dir, uid, gid); err != nil || changed != 0 {
		t.Fatal("Unexpected change to existing storage", changed, err)
	}
	for _, name := range append(files, others...) {
		data, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil || string(data) != name {
			t.Fatal("Storage contents changed", name, err)
		}
	}
}

func TestContainerStorageRejectsLinks(t *testing.T) {
	tests := []struct {
		name, path string
		link       func(string, string) error
	}{
		{"IconsDirectory", "icons", os.Symlink},
		{"ConfigSymlink", "config.json", os.Symlink},
		{"KeyHardLink", "secret.key", os.Link},
		{"IconSymlink", "icons/101.jpg", os.Symlink},
		{"IconHardLink", "icons/101.jpg", os.Link},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			target := filepath.Join(t.TempDir(), "outside")
			if err := os.WriteFile(target, []byte("Unchanged"), 0600); err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(dir, tt.path)
			if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
				t.Fatal(err)
			}
			if err := tt.link(target, path); err != nil {
				t.Fatal(err)
			}
			changed, err := prepareContainerStorage(dir, os.Geteuid(), os.Getegid())
			if changed != 0 || err == nil || !strings.Contains(err.Error(), path) {
				t.Fatal("Expected a path-specific error before changing ownership", changed, err)
			}
		})
	}
}

func TestContainerStorageRejectsUnrelatedDirectory(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "keep.txt"), []byte("Unrelated"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"", "icons"} {
		if name != "" {
			if err := os.Mkdir(filepath.Join(dir, name), 0700); err != nil {
				t.Fatal(err)
			}
		}
		if changed, err := prepareContainerStorage(dir, os.Geteuid(), os.Getegid()); changed != 0 || err == nil || !strings.Contains(err.Error(), dir) {
			t.Fatal("Expected a dedicated directory error", changed, err)
		}
	}
}

func TestPrivateDataDirectories(t *testing.T) {
	dir := t.TempDir()
	icons := filepath.Join(dir, "icons")
	if err := os.Mkdir(icons, 0700); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{dir, icons} {
		if err := os.Chmod(path, 0755); err != nil {
			t.Fatal(err)
		}
	}
	if err := prepareDataDir(dir); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{dir, icons} {
		if info, err := os.Stat(path); err != nil || info.Mode().Perm() != 0700 {
			t.Fatal("Expected a private data directory", path, err)
		}
	}
}
