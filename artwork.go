package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"image"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
)

func validCachedIcon(path string) bool {
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	cfg, _, err := image.DecodeConfig(f)
	return err == nil && cfg.Width == cfg.Height && cfg.Width >= 8 && cfg.Width <= 2048
}

func avatarKey(p steamProfile) string {
	if validHex(p.AvatarHash, 40) {
		return strings.ToLower(p.AvatarHash)
	}
	raw := p.AvatarMedium
	if raw == "" {
		raw = p.Avatar
	}
	if raw == "" {
		raw = p.AvatarFull
	}
	if raw == "" {
		return ""
	}
	digest := sha256.Sum256([]byte(raw))
	return hex.EncodeToString(digest[:])
}

func (a *App) refreshProfile(c Config) {
	if c.APIKey == "" {
		return
	}
	a.profileMu.Lock()
	defer a.profileMu.Unlock()
	ctx, cancel := context.WithTimeout(a.ctx, 25*time.Second)
	defer cancel()
	p, err := a.steam.profile(ctx, c)
	if err != nil {
		return
	}
	key := avatarKey(p)
	path := filepath.Join(a.dir, "avatar.jpg")
	a.mu.Lock()
	changed := false
	if a.config != nil && a.config.APIKey != "" && p.Name != "" && a.config.SteamName != p.Name {
		next := *a.config
		next.SteamName = p.Name
		if err := saveConfig(a.dir, &next, false); err != nil {
			log.Print("Could not save refreshed Steam profile name: ", err)
		} else {
			a.config = &next
			changed = true
		}
	}
	if p.Created > 0 && p.Created <= time.Now().Unix() {
		created := timestamp(time.Unix(p.Created, 0))
		if a.db.AccountCreated != created {
			a.db.AccountCreated = created
			changed = true
		}
	}
	cached := key != "" && a.db.AvatarHash == key && validCachedIcon(path)
	a.mu.Unlock()
	downloaded := false
	if !cached && key != "" {
		for _, address := range []string{p.AvatarMedium, p.Avatar, p.AvatarFull} {
			if avatarURL(address) && a.steam.downloadSquare(ctx, address, path) == nil {
				downloaded = true
				break
			}
		}
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if downloaded {
		a.db.AvatarHash = key
		changed = true
	}
	if changed {
		a.artworkRevision++
		if err := a.saveLocked(); err != nil {
			log.Print("Profile checkpoint failed: ", err)
		}
	}
}

func (a *App) serveIcon(w http.ResponseWriter, r *http.Request, s Session) {
	name := r.PathValue("file")
	if !strings.HasSuffix(name, ".jpg") || !validAppID(strings.TrimSuffix(name, ".jpg")) {
		http.NotFound(w, r)
		return
	}
	path := filepath.Join(a.dir, "icons", name)
	if !validCachedIcon(path) {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Cache-Control", "private, no-cache")
	http.ServeFile(w, r, path)
}

func (a *App) serveAvatar(w http.ResponseWriter, r *http.Request, s Session) {
	path := filepath.Join(a.dir, "avatar.jpg")
	if !validCachedIcon(path) {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Cache-Control", "private, no-cache")
	http.ServeFile(w, r, path)
}
