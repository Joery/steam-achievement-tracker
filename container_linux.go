package main

import (
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
)

func containerID(name string) (int, error) {
	raw, ok := os.LookupEnv(name)
	if !ok {
		return 10001, nil
	}
	n, err := strconv.ParseUint(raw, 10, 31)
	if err != nil || n == 0 || strconv.FormatUint(n, 10) != raw {
		return 0, fmt.Errorf("%s must be a decimal ID from 1 to 2147483647 without leading zeros", name)
	}
	return int(n), nil
}

func startContainer(args []string) error {
	health := len(args) == 1 && args[0] == "--healthcheck"
	if os.Geteuid() == 0 {
		uid, err := containerID("PUID")
		if err != nil {
			return err
		}
		gid, err := containerID("PGID")
		if err != nil {
			return err
		}
		if !health {
			changed, err := prepareContainerStorage("/data", uid, gid)
			if err != nil {
				return fmt.Errorf("Preparing /data for UID %d, GID %d failed: %w. Check the dedicated mount, PUID/PGID and ownership permissions", uid, gid, err)
			}
			if changed > 0 {
				log.Printf("Updated ownership of %d storage entries under /data to UID %d, GID %d", changed, uid, gid)
			}
		}
		if err := syscall.Setgroups(nil); err != nil {
			return fmt.Errorf("Clearing supplementary groups requires SETGID: %w", err)
		}
		if err := syscall.Setgid(gid); err != nil {
			return fmt.Errorf("Switching to GID %d requires SETGID: %w", gid, err)
		}
		if err := syscall.Setuid(uid); err != nil {
			return fmt.Errorf("Switching to UID %d requires SETUID: %w", uid, err)
		}
	}
	if os.Geteuid() == 0 || os.Getegid() == 0 {
		return fmt.Errorf("SAT requires a non-root UID and GID, got UID %d, GID %d", os.Geteuid(), os.Getegid())
	}
	if health {
		return syscall.Exec("/bin/busybox", []string{"busybox", "wget", "-q", "-O", "/dev/null", "http://127.0.0.1:8080/healthz"}, os.Environ())
	}
	const binary = "/usr/local/bin/sat"
	command := []string{binary, "-data", "/data", "-listen", ":8080"}
	return syscall.Exec(binary, append(command, args...), os.Environ())
}

func managedContainerFile(name string, icons bool) bool {
	if icons {
		id, ok := strings.CutSuffix(name, ".jpg")
		return ok && validAppID(id)
	}
	switch name {
	case "config.json", "games.json", "games.json.bak", "secret.key", "avatar.jpg":
		return true
	}
	return false
}

func prepareContainerStorage(path string, uid, gid int) (int, error) {
	changed := 0
	for _, apply := range []bool{false, true} {
		fd, err := syscall.Open(path, syscall.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0)
		if err != nil {
			return changed, &os.PathError{Op: "open", Path: path, Err: err}
		}
		root := os.NewFile(uintptr(fd), path)
		err = visitContainerDir(root, false, func(file *os.File, stat *syscall.Stat_t) error {
			if !apply || (int(stat.Uid) == uid && int(stat.Gid) == gid) {
				return nil
			}
			if err := file.Chown(uid, gid); err != nil {
				return fmt.Errorf("Current owner UID %d, GID %d: %w", stat.Uid, stat.Gid, err)
			}
			changed++
			return nil
		})
		root.Close()
		if err != nil {
			return changed, err
		}
	}
	return changed, nil
}

func visitContainerDir(dir *os.File, icons bool, visit func(*os.File, *syscall.Stat_t) error) error {
	info, err := dir.Stat()
	if err != nil {
		return err
	}
	parent := info.Sys().(*syscall.Stat_t)
	entries, err := dir.ReadDir(-1)
	if err != nil {
		return err
	}
	known, other := 0, false
	for _, entry := range entries {
		name := entry.Name()
		isDir := !icons && name == "icons"
		if !isDir && !managedContainerFile(name, icons) {
			other = true
			continue
		}
		known++
		path := filepath.Join(dir.Name(), name)
		if isDir && !entry.IsDir() || !isDir && !entry.Type().IsRegular() {
			return fmt.Errorf("Expected an ordinary SAT file or directory at %s", path)
		}
		flags := syscall.O_RDONLY | syscall.O_NOFOLLOW | syscall.O_CLOEXEC | syscall.O_NONBLOCK
		if isDir {
			flags |= syscall.O_DIRECTORY
		}
		fd, err := syscall.Openat(int(dir.Fd()), name, flags, 0)
		if err != nil {
			return &os.PathError{Op: "open", Path: path, Err: err}
		}
		file := os.NewFile(uintptr(fd), path)
		child, err := file.Stat()
		if err == nil {
			stat := child.Sys().(*syscall.Stat_t)
			switch {
			case stat.Dev != parent.Dev:
				err = fmt.Errorf("Unexpected filesystem boundary at %s", path)
			case isDir:
				err = visitContainerDir(file, true, visit)
			case !child.Mode().IsRegular() || stat.Nlink != 1:
				err = fmt.Errorf("Expected a regular SAT file with one link at %s", path)
			default:
				err = visit(file, stat)
			}
		}
		file.Close()
		if err != nil {
			return err
		}
	}
	if !icons && other && known < 2 {
		return fmt.Errorf("Unrecognised contents in %s, use an empty folder or an existing SAT data directory", dir.Name())
	}
	return visit(dir, parent)
}
