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

func (a *App) queueIcon(id string, refresh bool) {
	if a.ctx.Err() != nil || !validAppID(id) {
		return
	}
	a.mu.Lock()
	g, exists := a.db.Games[id]
	if !exists || !g.Tracked || a.iconPending[id] {
		a.mu.Unlock()
		return
	}
	path := filepath.Join(a.dir, "icons", id+".jpg")
	if validCachedIcon(path) {
		if !refresh && g.IconError == "" && (g.IconAttempt != "" || g.IconHash == "") {
			a.mu.Unlock()
			return
		}
	} else if _, err := os.Stat(path); err == nil {
		_ = os.Remove(path)
		refresh = true
	}
	if t, e := time.Parse(time.RFC3339, g.IconAttempt); !refresh && e == nil && time.Since(t) < 24*time.Hour {
		a.mu.Unlock()
		return
	}
	a.iconPending[id] = true
	a.mu.Unlock()
	a.background(func() {
		select {
		case a.iconSlots <- struct{}{}:
		case <-a.ctx.Done():
			a.mu.Lock()
			delete(a.iconPending, id)
			a.mu.Unlock()
			return
		}
		defer func() { <-a.iconSlots }()
		ctx, cancel := context.WithTimeout(a.ctx, 50*time.Second)
		defer cancel()
		hash, err := a.steam.fetchIcon(ctx, a.dir, id, g.IconHash, refresh)
		a.mu.Lock()
		cur := a.db.Games[id]
		changed := cur.IconHash != g.IconHash
		if !changed && a.ctx.Err() == nil {
			cur.IconAttempt = timestamp(time.Now())
			if err != nil {
				cur.IconError = err.Error()
			} else {
				if cur.IconHash == "" {
					cur.IconHash = hash
				}
				cur.IconError = ""
			}
		}
		a.artworkRevision++
		a.db.Games[id] = cur
		delete(a.iconPending, id)
		if e := a.saveLocked(); e != nil {
			log.Print("Icon checkpoint failed: ", e)
		}
		a.mu.Unlock()
		if changed {
			a.queueIcon(id, false)
		}
	})
}
